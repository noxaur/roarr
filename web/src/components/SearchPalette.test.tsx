// @vitest-environment happy-dom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { forget } from "@/lib/cache";
import { Router } from "@/lib/router";
import { SearchPalette } from "./SearchPalette";

vi.mock("@/lib/store", () => ({ useStore: () => ({ library: [] }) }));
vi.mock("@/lib/prefetch", () => ({ prefetch: vi.fn() }));

let root: ReturnType<typeof createRoot>;
const request = vi.fn<typeof fetch>();
const results = () => Response.json({ results: [{ kind: "movie", title: "Dune", tmdbId: 42 }] });
const render = (open: boolean) => act(async () => root.render(
  <Router><SearchPalette open={open} onOpenChange={vi.fn()} /></Router>,
));

function type(term: string) {
  const input = document.querySelector<HTMLInputElement>("[cmdk-input]")!;
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, term);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

async function advance(ms = 150) {
  await act(async () => { await vi.advanceTimersByTimeAsync(ms); });
}

beforeEach(async () => {
  vi.useFakeTimers();
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("fetch", request);
  root = createRoot(document.body.appendChild(document.createElement("div")));
  await render(true);
});

afterEach(() => {
  act(() => root.unmount());
  document.body.replaceChildren();
  forget("");
  request.mockReset();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

it("cancels obsolete lookups and retries a closed lookup without losing completed results", async () => {
  request.mockImplementation((_, init) => new Promise((_, reject) => {
    init?.signal?.addEventListener("abort", () => reject(init.signal!.reason));
  }));
  type("du");
  await advance(149);
  expect(request).not.toHaveBeenCalled();
  await advance(1);
  expect(request.mock.calls[0][0]).toBe("/api/discover?q=du");
  type("dune");
  expect(request.mock.calls[0][1]?.signal?.aborted).toBe(true);
  await advance();
  await render(false);
  expect(request.mock.calls[1][1]?.signal?.aborted).toBe(true);

  request.mockResolvedValueOnce(results());
  await render(true);
  type("dune");
  await advance();
  expect(document.body.textContent).toContain("Dune");
  type("d");
  expect(document.body.textContent).not.toContain("Dune");
  type("DUNE");
  expect(document.body.textContent).toContain("Dune");
  await advance();
  expect(request).toHaveBeenCalledTimes(3);
});

it("shows a connection failure for the current term and lets the next lookup recover", async () => {
  request.mockRejectedValueOnce(new TypeError("offline")).mockResolvedValueOnce(results());
  type("dun");
  await advance();
  expect(document.body.textContent).toContain("offline");
  type("dune");
  expect(document.body.textContent).not.toContain("offline");
  await advance();
  expect(document.body.textContent).toContain("Dune");
});
