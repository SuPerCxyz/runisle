import type { MeasuredBrowserItem, MeasuredDesktop } from "./vm-images";

export type DesktopState = "available" | "unavailable" | "unobserved";
export type ToolCategory = "runtime" | "build" | "system" | "other";

export const browserFilterNames = ["chrome", "chromium", "chromium-headless-shell", "firefox", "webkit", "edge"] as const;

export function desktopState(desktop?: MeasuredDesktop): DesktopState {
  if (!desktop) return "unobserved";
  return desktop.available ? "available" : "unavailable";
}

const environmentLabels: Record<string, string> = {
  gnome: "GNOME",
  kde: "KDE",
  xfce: "XFCE",
  lxde: "LXDE",
  mate: "MATE",
  cinnamon: "Cinnamon",
  budgie: "Budgie",
  sway: "Sway",
  i3: "i3",
  openbox: "Openbox",
};

export function desktopEnvironmentLabel(value: string): string {
  return environmentLabels[value.trim().toLowerCase()] ?? value;
}

const displayServerLabels: Record<string, string> = {
  x11: "X11",
  wayland: "Wayland",
};

export function displayServerLabel(value: string): string {
  return displayServerLabels[value.trim().toLowerCase()] ?? value;
}

export function browserDisplayName(item: Pick<MeasuredBrowserItem, "name" | "source">): string {
  const name = String(item.name).trim().toLowerCase();
  if (item.source === "playwright") {
    switch (name) {
      case "chrome": return "Playwright Chrome";
      case "chromium": return "Playwright Chromium";
      case "chromium-headless-shell": return "Playwright Chromium Headless Shell";
      case "firefox": return "Playwright Firefox";
      case "webkit": return "Playwright WebKit";
      case "edge": return "Playwright Microsoft Edge";
      default: return "Playwright " + item.name;
    }
  }
  switch (name) {
    case "chrome": return "Google Chrome";
    case "chromium": return "Chromium";
    case "chromium-headless-shell": return "Chromium Headless Shell";
    case "firefox": return "Firefox";
    case "webkit": return "WebKit";
    case "edge": return "Microsoft Edge";
    default: return item.name;
  }
}

export function browserShortName(item: Pick<MeasuredBrowserItem, "name" | "source">): string {
  if (item.source === "playwright") {
    return item.name === "edge" ? "Playwright Edge" : browserDisplayName(item);
  }
  switch (String(item.name).trim().toLowerCase()) {
    case "chrome": return "Chrome";
    case "chromium": return "Chromium";
    case "chromium-headless-shell": return "Chromium Headless Shell";
    case "firefox": return "Firefox";
    case "webkit": return "WebKit";
    case "edge": return "Edge";
    default: return item.name;
  }
}

export function isPlaywrightWebKit(item: Pick<MeasuredBrowserItem, "name" | "source">): boolean {
  return item.source === "playwright" && item.name === "webkit";
}

const runtimeTools = new Set([
  "python", "python2", "python3", "go", "golang", "node", "nodejs", "npm", "pnpm", "yarn",
  "pip", "pip3", "php", "ruby", "java", "javac", "openjdk", "rustc", "rust", "cargo",
  "dotnet", "perl", "bun", "deno", "lua", "kotlin", "kotlinc", "scala", "erlang", "elixir",
]);

const buildTools = new Set([
  "gcc", "g++", "cc", "c++", "clang", "clang++", "make", "cmake", "ninja", "gdb", "lldb",
  "ld", "lld", "ar", "objdump", "readelf", "strip", "pkg-config", "pkgconf", "meson",
  "autoconf", "automake", "libtool", "maven", "mvn", "gradle", "ant", "msbuild", "xcrun",
  "llvm", "gcov", "valgrind", "strace", "ltrace", "bison", "flex",
]);

const systemTools = new Set([
  "git", "busybox", "curl", "wget", "openssl", "ssh", "sshd", "scp", "sftp", "tar",
  "gzip", "bzip2", "xz", "zip", "unzip", "jq", "yq", "dnf", "yum", "apt", "apt-get",
  "apk", "zypper", "pacman", "rpm", "dpkg", "bash", "sh", "dash", "zsh", "coreutils",
  "sed", "awk", "grep", "find", "file", "which", "sudo", "su", "systemctl", "mount",
  "umount", "ip", "ifconfig", "netstat", "ss", "ping", "dig", "nslookup", "host", "rsync",
  "vim", "nano", "less", "more", "ps", "top", "kill", "uname", "env", "date", "ln", "cp",
  "mv", "rm", "mkdir", "chmod", "chown", "id", "whoami", "docker", "podman",
]);

function baseToolName(name: string): string {
  const raw = name.trim().toLowerCase();
  return raw.replace(/[-.]?\d+(?:\.\d+)*$/, "");
}

export function toolCategory(name: string): ToolCategory {
  const raw = name.trim().toLowerCase();
  const base = baseToolName(raw);
  if (runtimeTools.has(raw) || runtimeTools.has(base)) return "runtime";
  if (buildTools.has(raw) || buildTools.has(base)) return "build";
  if (systemTools.has(raw) || systemTools.has(base)) return "system";
  return "other";
}

const categoryOrder: ToolCategory[] = ["runtime", "build", "system", "other"];

export function groupTools<T extends { name: string }>(tools: T[]): { category: ToolCategory; tools: T[] }[] {
  const groups = new Map<ToolCategory, T[]>(categoryOrder.map((category) => [category, []]));
  for (const tool of tools) groups.get(toolCategory(tool.name))!.push(tool);
  return categoryOrder
    .map((category) => ({ category, tools: groups.get(category)! }))
    .filter((group) => group.tools.length > 0);
}

// Pick a compact, useful list of observed tools: runtimes and build tools first.
export function keySoftwareLabels(tools: { name: string; version?: string }[], limit = 5): string[] {
  const priority: ToolCategory[] = ["runtime", "build", "system", "other"];
  const ordered = priority.flatMap((category) =>
    tools.filter((tool) => toolCategory(tool.name) === category));
  const seen = new Set<string>();
  const labels: string[] = [];
  for (const tool of ordered) {
    const name = tool.name.trim();
    if (!name) continue;
    const key = name.toLowerCase();
    if (seen.has(key)) continue;
    seen.add(key);
    const version = tool.version?.trim();
    labels.push(version ? `${name} ${version}` : name);
    if (labels.length >= limit) break;
  }
  return labels;
}
