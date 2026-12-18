#!/bin/sh
# Idempotent non-root user bootstrap for a freshly created agentctl sandbox.
# Invoked as: incus exec <instance> -- sh -s -- <username> [<host uid>], with this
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
# $2, when given, is the uid of the host user running agentctl. Incus
# shares host folders into the VM with their host owners unchanged, so the
# sandbox user can only use a folder agentctl created for it (mode 0700,
# owned by the host user) if it has the same uid. Without it, or for a uid
# outside the regular-user range, the sandbox user gets 1500.
HOST_UID="${2:-}"
WANT_UID=1500
case "$HOST_UID" in
    ''|*[!0-9]*) ;;
    *) if [ "$HOST_UID" -ge 1000 ] && [ "$HOST_UID" -lt 60000 ]; then WANT_UID=$HOST_UID; fi ;;
esac

# uid_in_use UID succeeds when a process runs as UID.
uid_in_use() {
    for st in /proc/[0-9]*/status; do
        [ -r "$st" ] || continue
        if awk -v u="$1" '$1 == "Uid:" { found = ($2 == u) } END { exit !found }' "$st" 2>/dev/null; then
            return 0
        fi
    done
    return 1
}

# free_id prints the first number from 1500 up that is neither a uid nor
# a gid.
free_id() {
    n=1500
    while getent passwd "$n" >/dev/null 2>&1 || getent group "$n" >/dev/null 2>&1; do
        n=$((n + 1))
    done
    echo "$n"
}

# take_uid gives WANT_UID up for the sandbox user when the image's own
# account holds it: on a fresh image that is a default login account
# nobody uses (Ubuntu's "ubuntu" at 1000). The account is kept, only
# renumbered, together with its own group and home. It is left alone when
# it isn't a regular account under /home, when anything runs as it, or
# without usermod; the sandbox user then gets another uid.
take_uid() {
    entry=$(getent passwd "$WANT_UID" 2>/dev/null) || return 0
    other=${entry%%:*}
    [ "$other" != "$USERNAME" ] || return 0
    home=$(echo "$entry" | cut -d: -f6)
    gid=$(echo "$entry" | cut -d: -f4)
    case "$home" in /home/*) ;; *) return 1 ;; esac
    command -v usermod >/dev/null 2>&1 || return 1
    if uid_in_use "$WANT_UID"; then return 1; fi
    new=$(free_id)
    usermod -u "$new" "$other" || return 1
    if [ "$gid" = "$WANT_UID" ] && command -v groupmod >/dev/null 2>&1 &&
        [ "$(getent group "$gid" | cut -d: -f1)" = "$other" ]; then
        groupmod -g "$new" "$other" && usermod -g "$new" "$other" 2>/dev/null || true
        if [ -d "$home" ]; then find "$home" -xdev -gid "$gid" -exec chgrp -h "$new" {} + 2>/dev/null || true; fi
    fi
    echo "AGENTCTL_NOTE=the image's account $other moved from uid $WANT_UID to $new, so the sandbox user can have uid $WANT_UID"
}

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

# Prefer WANT_UID (the host user's, else 1500). If the image's own account
# has it, try to move that account; failing that, fall back to 1500, and
# then to whatever the OS assigns.
UID_ARG=""
if command -v getent >/dev/null 2>&1; then
    if [ "$WANT_UID" != 1500 ] && getent passwd "$WANT_UID" >/dev/null 2>&1; then
        take_uid || true
    fi
    if getent passwd "$WANT_UID" >/dev/null 2>&1; then
        WANT_UID=1500
    fi
    if ! getent passwd "$WANT_UID" >/dev/null 2>&1; then
        UID_ARG="$WANT_UID"
    fi
elif awk -F: -v u="$WANT_UID" '$3 == u { found = 1 } END { exit !found }' /etc/passwd 2>/dev/null; then
    # No getent to check with, and /etc/passwd has the uid: let the OS pick.
    UID_ARG=""
else
    UID_ARG="$WANT_UID"
fi
# The user's own group gets the same number when it is free.
GROUP_ARG=""
if [ -n "$UID_ARG" ] && command -v getent >/dev/null 2>&1 &&
    ! getent group "$UID_ARG" >/dev/null 2>&1 && ! getent group "$USERNAME" >/dev/null 2>&1; then
    GROUP_ARG="$UID_ARG"
fi

if command -v useradd >/dev/null 2>&1; then
    if [ -n "$GROUP_ARG" ] && command -v groupadd >/dev/null 2>&1; then
        groupadd -g "$GROUP_ARG" "$USERNAME"
        useradd -m -s /bin/bash -u "$UID_ARG" -g "$USERNAME" "$USERNAME"
    elif [ -n "$UID_ARG" ]; then
        useradd -m -s /bin/bash -u "$UID_ARG" "$USERNAME"
    else
        useradd -m -s /bin/bash "$USERNAME"
    fi
elif command -v adduser >/dev/null 2>&1; then
    if [ -n "$GROUP_ARG" ] && command -v addgroup >/dev/null 2>&1; then
        addgroup -g "$GROUP_ARG" "$USERNAME"
        adduser -D -s /bin/sh -u "$UID_ARG" -G "$USERNAME" "$USERNAME"
    elif [ -n "$UID_ARG" ]; then
        adduser -D -s /bin/sh -u "$UID_ARG" "$USERNAME"
    else
        adduser -D -s /bin/sh "$USERNAME"
    fi
else
    echo "agentctl: neither useradd nor adduser found on this image; cannot provision a non-root user" >&2
    exit 1
fi

finish
