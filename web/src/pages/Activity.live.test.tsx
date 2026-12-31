// @vitest-environment happy-dom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";
import { ConfirmProvider } from "@/components/Confirm";
import * as kit from "@/components/kit";
import { Router } from "@/lib/router";
import { StoreProvider } from "@/lib/store";
import { ActivityPage } from "./Activity";

it("renders only the changed progress bar when the live queue is reordered", async () => {
  const socket = { onmessage: vi.fn(), close: vi.fn() };
  vi.stubGlobal("WebSocket", vi.fn(() => socket));
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const bar = vi.spyOn(kit, "Bar");
  const root = createRoot(document.body.appendChild(document.createElement("div")));
  const active = { id: "a", title: "Aurora", status: "downloading", progress: 0.4 };
  const queued = { id: "b", title: "Nightfall", status: "queued", progress: 0 };
  const send = (items: (typeof active)[]) => act(() => {
    socket.onmessage({ data: JSON.stringify({ type: "activity", items, errors: {} }) });
  });
  try {
    await act(async () => root.render(
      <Router><StoreProvider><ConfirmProvider><ActivityPage /></ConfirmProvider></StoreProvider></Router>,
    ));
    await send([active, queued]);
    expect(bar).toHaveBeenCalledTimes(2);
    const menu = document.querySelector('[aria-label="More for Nightfall"]');
    expect(menu).not.toBeNull();
    bar.mockClear();
    await send([queued, { ...active, progress: 0.8 }]);
    expect(bar.mock.calls.map(([props]) => props.label)).toEqual(["Aurora"]);
    expect(document.querySelector('[aria-label="Aurora"]')?.getAttribute("aria-valuenow")).toBe("80");
    expect(document.querySelector('button[aria-label^="More for"]')).toBe(menu);
  } finally {
    act(() => root.unmount());
    document.body.replaceChildren();
    bar.mockRestore();
    vi.unstubAllGlobals();
  }
});
