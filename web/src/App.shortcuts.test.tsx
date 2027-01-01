// @vitest-environment happy-dom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { api } from "./lib/api";

let root: ReturnType<typeof createRoot>;

beforeEach(async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("localStorage", { getItem: () => null, setItem: vi.fn() });
  const socket = { onmessage: vi.fn(), close: vi.fn() };
  vi.stubGlobal("WebSocket", vi.fn(() => socket));
  vi.spyOn(api, "me").mockResolvedValue({ authenticated: true, authMode: "none", version: "test" });
  const { App } = await import("./App");
  const container = document.body.appendChild(document.createElement("div"));
  container.id = "root";
  root = createRoot(container);
  await act(async () => root.render(<App />));
  const items = [1, 2].map((id) => ({ id, key: `tv:${id}`, kind: "tv", title: `Show ${id}`, have: 1, total: 1, monitored: true }));
  act(() => { socket.onmessage({ data: JSON.stringify({ type: "snapshot", etag: "a", items }) }); });
});

afterEach(() => {
  act(() => root.unmount());
  document.body.replaceChildren();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

async function press(key: string, ctrlKey = false) {
  const e = new KeyboardEvent("keydown", { key, ctrlKey, bubbles: true, cancelable: true });
  await act(async () => { document.activeElement!.dispatchEvent(e); });
  return e.defaultPrevented;
}

it("handles keys without searching the document or app root for overlays", async () => {
  const [first, second] = document.querySelectorAll<HTMLAnchorElement>("a[data-sel]");
  act(() => first.focus());
  const doc = vi.spyOn(document, "querySelector");
  const app = vi.spyOn(document.getElementById("root")!, "querySelector");
  await press("Shift");
  await press("ArrowRight");
  expect(document.activeElement).toBe(second);
  await press("Escape");
  await press("d");
  expect(doc).not.toHaveBeenCalled();
  expect(app).not.toHaveBeenCalled();
});

it("leaves a selection alone while dialogs and menus handle keys", async () => {
  const first = document.querySelector<HTMLAnchorElement>("a[data-sel]")!;
  const dismiss = async (role: string) => {
    const overlay = document.querySelector(`[role=${role}]`);
    expect(overlay).not.toBeNull();
    expect(await press("ArrowRight")).toBe(false);
    expect(await press("a", true)).toBe(false);
    expect(await press("z", true)).toBe(false);
    expect(await press("d")).toBe(false);
    await press("Escape");
    expect(overlay!.isConnected).toBe(false);
    expect(document.querySelector("[data-selection-bar] b")?.textContent).toBe("1");
  };
  act(() => first.focus());
  await press("x");
  await press(" ");
  await dismiss("dialog");
  await press("Delete");
  await dismiss("alertdialog");
  await act(async () => { first.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, button: 2 })); });
  await dismiss("menu");
  act(() => document.querySelector<HTMLButtonElement>("main [aria-haspopup=menu]")!.focus());
  await press("Enter");
  await dismiss("menu");
  await press("Escape");
  expect(document.querySelector("[data-selection-bar]")).toBeNull();
});

it("leaves typing to the filter and lets D close its own drawer", async () => {
  await press("f");
  expect(document.activeElement).toBe(document.querySelector("input[placeholder=Filter]"));
  for (const key of ["ArrowRight", "d"]) expect(await press(key)).toBe(false);
  expect(await press("a", true)).toBe(false);
  await press("Escape");
  await press("d");
  expect(document.querySelector("[data-downloads]")).not.toBeNull();
  await press("d");
  expect(document.querySelector("[data-downloads]")).toBeNull();
});
