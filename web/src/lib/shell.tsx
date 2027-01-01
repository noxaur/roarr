import { createContext, useContext } from "react";

export const LIBRARY_FILTERS = [
  ["all", "Everything"],
  ["missing", "Missing"],
  ["downloading", "Downloading"],
  ["unmonitored", "Not monitored"],
  ["pinned", "Pinned"],
] as const;

// App-wide overlays any page can open: search, the downloads drawer and the
// keyboard shortcut sheet.

export interface Shell {
  openSearch: () => void;
  toggleDownloads: () => void;
  openShortcuts: () => void;
}

export const ShellCtx = createContext<Shell | null>(null);

export function useShell(): Shell {
  const s = useContext(ShellCtx);
  if (!s) throw new Error("useShell outside the app shell");
  return s;
}

// Our overlays portal to body, sometimes inside a positioning wrapper.
// Skip the app root so a keystroke never searches the entire library.
export function hasOverlay(selector = "[role=dialog],[role=alertdialog],[role=menu]"): boolean {
  for (const child of document.body.children) {
    if (child.id !== "root" && (child.matches(selector) || child.querySelector(selector))) return true;
  }
  return false;
}

/** True when a key press belongs to a text field or an open dialog/menu. */
export function keyIsBusy(e: KeyboardEvent): boolean {
  const t = e.target;
  if (t instanceof HTMLElement && (t.isContentEditable || ["INPUT", "TEXTAREA", "SELECT"].includes(t.tagName))) return true;
  return hasOverlay();
}
