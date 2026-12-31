// @vitest-environment happy-dom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";
import { StoreProvider, useStore } from "./store";

function Shelf() {
  const { library } = useStore();
  return library.map((item) => item.title).join(", ");
}

it("shows a lone service by the next frame but never paints it over newer library data", async () => {
  vi.useFakeTimers();
  const socket = { onmessage: vi.fn(), close: vi.fn() };
  vi.stubGlobal("WebSocket", vi.fn(() => socket));
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const host = document.createElement("div");
  const root = createRoot(host);
  const tv = { key: "tv:1", kind: "tv", title: "Severance" };
  const movie = { key: "movie:11", kind: "movie", title: "Dune" };
  const send = (msg: object) => act(() => {
    socket.onmessage({ data: JSON.stringify(msg) });
  });
  const paint = () => act(() => { vi.advanceTimersByTime(20); });
  try {
    await act(async () => root.render(<StoreProvider><Shelf /></StoreProvider>));
    await send({ type: "preview", items: [tv] });
    expect(host.textContent).toBe("");
    await paint();
    expect(host.textContent).toBe("Severance");

    await send({ type: "preview", items: [] });
    await send({ type: "preview", items: [tv] });
    await send({ type: "batch", offset: 0, items: [movie, tv] });
    expect(host.textContent).toBe("Dune, Severance");
    await paint();
    expect(host.textContent).toBe("Dune, Severance");
  } finally {
    act(() => root.unmount());
    vi.useRealTimers();
    vi.unstubAllGlobals();
  }
});
