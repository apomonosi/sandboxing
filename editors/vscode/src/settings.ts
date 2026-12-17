import * as path from "node:path";
import * as vscode from "vscode";
import { userScopeValue } from "./present";

export interface Settings {
  path: string;
  provider: string;
  defaultImage: string;
  allow: string[];
  allowPresets: string[];
  agentCommands: Record<string, string[]>;
  refreshSeconds: number;
  agentAlerts: "all" | "messages" | "off";
}

const DEFAULT_AGENTS: Record<string, string[]> = {
  claude: ["claude"],
  codex: ["codex"],
  opencode: ["opencode"],
  pi: ["pi"],
  gemini: ["gemini"],
  cursor: ["cursor-agent"],
};

/**
 * The extension's settings, from user and machine settings only. Every
 * one of them is declared machine-scoped as well, so VS Code itself
 * ignores them in a workspace; reading globalValue is the second lock.
 */
export function readSettings(): Settings {
  const c = vscode.workspace.getConfiguration("agentctl");
  const bin = userScopeValue(c.inspect<string>("path"), "agentctl").trim() || "agentctl";
  const agents = userScopeValue(c.inspect<unknown>("agentCommands"), DEFAULT_AGENTS);
  return {
    path: checkBinary(bin),
    provider: userScopeValue(c.inspect<string>("provider"), ""),
    defaultImage: userScopeValue(c.inspect<string>("defaultImage"), "").trim(),
    allow: strings(userScopeValue(c.inspect<unknown>("allow"), [])),
    allowPresets: strings(userScopeValue(c.inspect<unknown>("allowPresets"), [])),
    agentCommands: checkAgents(agents),
    agentAlerts: alertsSetting(userScopeValue(c.inspect<unknown>("agentAlerts"), "all")),
    refreshSeconds: Math.max(0, Number(userScopeValue(c.inspect<number>("refreshSeconds"), 15)) || 0),
  };
}

/**
 * A bare name (looked up on PATH) or an absolute path; a relative path
 * would be resolved against whatever directory the extension host runs
 * in.
 */
function checkBinary(bin: string): string {
  if (bin.includes("/") || bin.includes("\\")) {
    if (!path.isAbsolute(bin)) {
      throw new Error(`agentctl.path must be a command name or an absolute path, not ${JSON.stringify(bin)}`);
    }
  }
  return bin;
}

function checkAgents(v: unknown): Record<string, string[]> {
  if (typeof v !== "object" || v === null || Array.isArray(v)) {
    return DEFAULT_AGENTS;
  }
  const out: Record<string, string[]> = {};
  for (const [name, cmd] of Object.entries(v as Record<string, unknown>)) {
    if (Array.isArray(cmd) && cmd.length > 0 && cmd.every((a) => typeof a === "string")) {
      out[name] = cmd as string[];
    }
  }
  return Object.keys(out).length > 0 ? out : DEFAULT_AGENTS;
}

function alertsSetting(v: unknown): Settings["agentAlerts"] {
  return v === "messages" || v === "off" ? v : "all";
}

function strings(v: unknown): string[] {
  return Array.isArray(v) ? v.filter((x): x is string => typeof x === "string" && x.trim() !== "").map((x) => x.trim()) : [];
}
