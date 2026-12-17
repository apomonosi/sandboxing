// What every command shares: the output channel, progress and error
// reporting, and the workspace-trust check.

import * as vscode from "vscode";
import { AgentctlError } from "./agentctl";
import { displaySafe } from "./present";

/** The agentctl output channel; created on activation. */
export let output: vscode.OutputChannel;

export function createOutput(): vscode.OutputChannel {
  output = vscode.window.createOutputChannel("agentctl");
  return output;
}

/**
 * Commands that run git in the workspace folder wait for workspace
 * trust: a repository someone else wrote can configure git to run
 * commands. The command enablement already says so; this is the check
 * for callers that bypass it.
 */
export function requireTrust(): void {
  if (!vscode.workspace.isTrusted) {
    throw new Error("this runs git in your workspace folder; trust the workspace first");
  }
}

export function withProgress<T>(title: string, fn: () => Promise<T>): Thenable<T> {
  return vscode.window.withProgress({ location: vscode.ProgressLocation.Notification, title: displaySafe(title, 120) }, fn);
}

export function log(r: { stdout: string; stderr: string }): void {
  if (r.stdout) {
    output.append(r.stdout);
  }
  if (r.stderr) {
    output.append(r.stderr);
  }
}

export function report(e: unknown): void {
  const msg = e instanceof Error ? e.message : String(e);
  if (e instanceof AgentctlError) {
    output.appendLine(`agentctl ${e.args.join(" ")}: exit ${e.code}`);
    output.appendLine(e.stderr);
  }
  void vscode.window.showErrorMessage(displaySafe(msg, 600), "Show Output").then((pick) => {
    if (pick) {
      output.show();
    }
  });
}
