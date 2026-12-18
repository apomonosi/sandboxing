#!/bin/sh
# Idempotent non-root user bootstrap for a freshly created agentctl sandbox.
# Invoked as: incus exec <instance> -- sh -s -- <username>, with this
# script piped over stdin (see buildBootstrapUserArgs in translate.go) —
# never templated into a single command-line argument, to avoid any
# quoting hazards.
#
# Covers the two user-management ecosystems the images used throughout
# this project's docs/tests actually have: useradd (Debian/Ubuntu family)
# and adduser (Alpine/busybox family). On success, prints exactly one
# line of the form AGENTCTL_UID=<uid> so the caller can parse the
# resulting UID without needing a second round trip.
set -eu

USERNAME="${1:?username required}"
WANT_UID=1500

# populate_skel fills in any /etc/skel entry the account is missing.
#
# `useradd -m` copies /etc/skel itself, and busybox `adduser -D` normally
# does too — but "normally" depends on how busybox was compiled, and a
# home directory without .bashrc/.profile is invisible until someone
# wonders why their shell has no prompt and no PATH. Copying explicitly
# costs nothing and removes the question.
#
# Never overwrites: an entry that already exists is left exactly as it is,
# so re-running this (both the "user already exists" path below and the
# retry-on-next-start path) can't clobber a dotfile the user or an agent
# installer has since written.
populate_skel() {
    skel=/etc/skel
    [ -d "$skel" ] || return 0

    home=$(getent passwd "$USERNAME" 2>/dev/null | cut -d: -f6 || true)
    [ -n "$home" ] || home="/home/$USERNAME"
    [ -d "$home" ] || return 0

    # Iterated explicitly rather than `cp -Rn /etc/skel/. "$home"`: -n is a
    # GNU extension, not POSIX, and copies nothing at all on some busybox
    # builds.
    for src in "$skel"/* "$skel"/.[!.]*; do
        # An unmatched glob expands to the pattern itself.
        if [ ! -e "$src" ]; then
            continue
        fi
        dest="$home/$(basename "$src")"
        if [ -e "$dest" ]; then
            continue
        fi
        cp -R "$src" "$dest"
    done

    if getent group "$USERNAME" >/dev/null 2>&1; then
        chown -R "$USERNAME:$USERNAME" "$home"
    else
        chown -R "$USERNAME" "$home"
    fi
}

ensure_sudo_includedir() {
    mkdir -p /etc/sudoers.d
    if [ -f /etc/sudoers ] && ! grep -q '^#includedir /etc/sudoers.d' /etc/sudoers 2>/dev/null; then
        echo '#includedir /etc/sudoers.d' >> /etc/sudoers
    fi
}

write_nopasswd_sudoers() {
    ensure_sudo_includedir
    echo "$USERNAME ALL=(ALL) NOPASSWD:ALL" > "/etc/sudoers.d/agentctl-$USERNAME"
    chmod 0440 "/etc/sudoers.d/agentctl-$USERNAME"
}

# ensure_sudo installs sudo when the image lacks it and grants the user
# passwordless sudo. Agent installers rely on `sudo -n` (Node, ripgrep and
# fd for pi), so an account without it is incomplete, not merely
# unprivileged.
ensure_sudo() {
    if ! command -v sudo >/dev/null 2>&1; then
        if command -v apt-get >/dev/null 2>&1; then
            apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq sudo
        elif command -v apk >/dev/null 2>&1; then
            apk add --no-cache sudo
        fi
    fi
    write_nopasswd_sudoers
}

# home_of prints the user's home directory as passwd records it, falling
# back to /home/<user>.
home_of() {
    h=$(getent passwd "$USERNAME" 2>/dev/null | cut -d: -f6 || true)
    [ -n "$h" ] || h="/home/$USERNAME"
    echo "$h"
}

# ensure_home creates the user's home directory when it is missing.
# `useradd -m` / `adduser -D` normally create it, but an account can still
# exist without one: a bootstrap interrupted after the account was written,
# an account an earlier agentctl build or the image itself made, or a home
# removed since. Every non-root `agentctl exec` runs with --cwd set to the
# home, and Incus answers a missing cwd with "Error: Command not found" and
# exit 127 before the command even starts, so this must not be left to
# chance. An existing home is left as it is; populate_skel fixes its owner.
ensure_home() {
    home=$(home_of)
    [ -d "$home" ] && return 0
    mkdir -p "$home"
    if getent group "$USERNAME" >/dev/null 2>&1; then
        chown "$USERNAME:$USERNAME" "$home"
    else
        chown "$USERNAME" "$home"
    fi
    chmod 0700 "$home"
}

# finish brings an account, new or existing, to the state agentctl relies
# on, checks the home directory really is there and the user's, and reports
# the uid. Fails rather than report a uid for an account agentctl would
# then fail to use.
finish() {
    ensure_home
    ensure_sudo
    populate_skel
    home=$(home_of)
    if [ ! -d "$home" ]; then
        echo "agentctl: home directory $home of $USERNAME does not exist after bootstrap" >&2
        exit 1
    fi
    owner=$(ls -dn "$home" | awk '{ print $3 }')
    if [ "$owner" != "$(id -u "$USERNAME")" ]; then
        echo "agentctl: home directory $home is owned by uid $owner, not by $USERNAME" >&2
        exit 1
    fi
    echo "AGENTCTL_UID=$(id -u "$USERNAME")"
    exit 0
}

# Idempotent: re-running this after the user already exists repairs the
# account rather than creating it again (this is what makes the
# retry-on-next-start path safe to call repeatedly). An account created by
# an older agentctl build, by a bootstrap that stopped halfway, or on an
# image whose adduser skipped skel gets its missing home, sudo rule and
# dotfiles instead of being reported as ready while it is broken.
if id "$USERNAME" >/dev/null 2>&1; then
    finish
fi

# Prefer a fixed UID for predictability; fall back to whatever the OS
# assigns if it's already taken by a different account on this image.
UID_ARG=""
if command -v getent >/dev/null 2>&1; then
    if ! getent passwd "$WANT_UID" >/dev/null 2>&1; then
        UID_ARG="$WANT_UID"
    fi
else
    UID_ARG="$WANT_UID"
fi

if command -v useradd >/dev/null 2>&1; then
    if [ -n "$UID_ARG" ]; then
        useradd -m -s /bin/bash -u "$UID_ARG" "$USERNAME"
    else
        useradd -m -s /bin/bash "$USERNAME"
    fi
elif command -v adduser >/dev/null 2>&1; then
    if [ -n "$UID_ARG" ]; then
        adduser -D -s /bin/sh -u "$UID_ARG" "$USERNAME"
    else
        adduser -D -s /bin/sh "$USERNAME"
    fi
else
    echo "agentctl: neither useradd nor adduser found on this image; cannot provision a non-root user" >&2
    exit 1
fi

finish
