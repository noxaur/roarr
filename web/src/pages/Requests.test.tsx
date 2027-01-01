// @vitest-environment happy-dom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { api, type AutoResult, type RequestItem } from "@/lib/api";
import { Router } from "@/lib/router";
import { StoreProvider } from "@/lib/store";
import { RequestsPage } from "./Requests";

const movie = (id: number, status = "pending"): RequestItem => ({
  id, status, kind: "movie", title: `Film ${id}`, tmdbId: 100 + id, requestedBy: "Alex",
  createdAt: "2026-01-01T00:00:00Z", available: "pending", inLibrary: false,
});
const inbox = (...items: RequestItem[]) => ({ items, configured: true, autoFetch: false });
function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (e: Error) => void;
  const promise = new Promise<T>((done, fail) => { resolve = done; reject = fail; });
  return { promise, resolve, reject };
}

let root: ReturnType<typeof createRoot>;
const socket = { onmessage: vi.fn(), close: vi.fn() };
beforeEach(async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("WebSocket", vi.fn(() => socket));
  vi.spyOn(api, "requests").mockResolvedValueOnce(inbox(movie(1), movie(2), movie(3)));
  vi.spyOn(api, "requestAction").mockResolvedValue({ ok: true });
  root = createRoot(document.body.appendChild(document.createElement("div")));
  await act(async () => root.render(<Router><StoreProvider><RequestsPage /></StoreProvider></Router>));
});
afterEach(() => {
  act(() => root.unmount());
  document.body.replaceChildren();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

const titles = () => [...document.querySelectorAll("section > div")].map((row) => row.querySelector("a")?.textContent);
const button = (label: string, index = 0) => [...document.querySelectorAll("button")].filter((b) => b.textContent?.trim() === label)[index];
const click = (b: HTMLButtonElement) => act(async () => b.click());
const tab = (label: string) => act(async () => {
  button(label).dispatchEvent(new MouseEvent("mousedown", { bubbles: true, button: 0 }));
});

it("keeps the next action mounted and ignores a refresh overtaken by another decision", async () => {
  const first = deferred<ReturnType<typeof inbox>>();
  const second = deferred<ReturnType<typeof inbox>>();
  vi.mocked(api.requests).mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise);
  const next = button("Approve only", 1);
  await click(button("Decline"));
  expect(titles()).toEqual(["Film 2", "Film 3"]);
  expect(button("Approve only")).toBe(next);
  expect(next.disabled).toBe(false);
  await click(next);
  expect(titles()).toEqual(["Film 3"]);
  expect(api.requestAction).toHaveBeenCalledWith(2, "approve");
  expect(api.requests).toHaveBeenCalledTimes(3);
  await act(async () => second.resolve(inbox(movie(4), movie(3))));
  await act(async () => first.resolve(inbox(movie(2), movie(3))));
  expect(titles()).toEqual(["Film 4", "Film 3"]);
});

it("cancels obsolete list reads on decisions, tab changes and leaving Requests", async () => {
  vi.mocked(api.requests).mockRestore();
  const read = vi.fn<typeof fetch>((_, init) => new Promise((_, reject) => {
    const signal = init?.signal;
    signal?.addEventListener("abort", () => reject(signal.reason));
  }));
  vi.stubGlobal("fetch", read);

  await click(button("Decline"));
  await click(button("Approve only"));
  const [first, second] = read.mock.calls.map(([, init]) => init?.signal);
  expect(first?.aborted).toBe(true);
  expect(second?.aborted).toBe(false);
  expect(button("Retry")).toBeUndefined();
  expect(button("Decline").disabled).toBe(false);

  await tab("All");
  expect(second?.aborted).toBe(true);
  const all = read.mock.calls[2][1]?.signal;
  expect(all?.aborted).toBe(false);
  await act(async () => root.render(null));
  expect(all?.aborted).toBe(true);
});

it("only locks the pending decision and keeps a failed action retryable after a failed refresh", async () => {
  const slow = deferred<{ ok: boolean }>();
  vi.mocked(api.requestAction).mockReturnValueOnce(slow.promise).mockRejectedValueOnce(new Error("offline"));
  vi.mocked(api.requests).mockRejectedValueOnce(new Error("refresh failed"));
  await click(button("Decline"));
  expect(button("Approve only").disabled).toBe(true);
  await click(button("Approve only"));
  expect(api.requestAction).toHaveBeenCalledTimes(1);
  await click(button("Approve only", 1));
  expect(button("Approve only", 1).disabled).toBe(false);
  expect(titles()).toEqual(["Film 1", "Film 2", "Film 3"]);
  expect(api.requests).toHaveBeenCalledTimes(1);
  await act(async () => slow.resolve({ ok: true }));
  expect(document.body.textContent).toContain("refresh failed");
  expect(titles()).toEqual(["Film 2", "Film 3"]);
  vi.mocked(api.requests).mockResolvedValueOnce(inbox(movie(2), movie(3))).mockResolvedValueOnce(inbox(movie(3)));
  await click(button("Retry"));
  expect(document.body.textContent).not.toContain("refresh failed");
  await click(button("Approve only"));
  expect(titles()).toEqual(["Film 3"]);
});

it("waits for fresh seasons after a failed refresh before allowing Approve and get", async () => {
  const show = { ...movie(2), kind: "tv" as const, seasons: [1] };
  const retry = deferred<ReturnType<typeof inbox>>();
  vi.mocked(api.requests).mockResolvedValueOnce(inbox(movie(1), show))
    .mockRejectedValueOnce(new Error("offline")).mockReturnValueOnce(retry.promise)
    .mockResolvedValueOnce(inbox());
  vi.spyOn(api, "auto").mockResolvedValue({ grabs: [], waitedMs: 0, message: "Already queued" });
  await tab("All");
  await click(button("Decline"));
  expect(document.body.textContent).toContain("Season 1");
  expect(button("Decline").disabled).toBe(true);
  expect(button("Approve only").disabled).toBe(true);
  await click(button("Approve and get"));
  await click(button("Retry"));
  expect(button("Retry").disabled).toBe(true);
  await click(button("Approve and get"));
  expect(api.requestAction).toHaveBeenCalledTimes(1);
  expect(api.auto).not.toHaveBeenCalled();
  await act(async () => retry.resolve(inbox({ ...show, seasons: [2] })));
  expect(document.body.textContent).toContain("Season 2");
  await click(button("Approve and get"));
  expect(api.requestAction).toHaveBeenLastCalledWith(2, "approve");
  expect(api.auto).toHaveBeenCalledWith(expect.objectContaining({ seasons: [2] }));
});

it("applies a late approval to All, then keeps it out of a different tab", async () => {
  const approval = deferred<{ ok: boolean }>();
  const refresh = deferred<ReturnType<typeof inbox>>();
  const approved = deferred<ReturnType<typeof inbox>>();
  vi.mocked(api.requestAction).mockReturnValueOnce(approval.promise);
  vi.mocked(api.requests).mockResolvedValueOnce(inbox(movie(1), movie(4)))
    .mockReturnValueOnce(refresh.promise).mockReturnValueOnce(approved.promise);
  await click(button("Approve only"));
  await tab("All");
  expect(button("Decline").disabled).toBe(true);
  await act(async () => approval.resolve({ ok: true }));
  expect(api.requests).toHaveBeenLastCalledWith("all", expect.any(AbortSignal));
  expect(document.querySelector("section")?.textContent).toContain("approved");
  expect(titles()).toEqual(["Film 1", "Film 4"]);
  expect(button("Decline", 1)).toBeUndefined();
  expect(button("Decline").disabled).toBe(false);
  await tab("Approved");
  expect(api.requests).toHaveBeenLastCalledWith("approved", expect.any(AbortSignal));
  expect(titles()).toEqual([]);
  await act(async () => refresh.resolve(inbox(movie(4))));
  expect(titles()).toEqual([]);
  await act(async () => approved.resolve(inbox(movie(1, "approved"))));
  expect(titles()).toEqual(["Film 1"]);
});

it("reflects approval before Get finishes and keeps the live auto-fetch setting through refresh", async () => {
  const get = deferred<AutoResult>();
  const refresh = deferred<ReturnType<typeof inbox>>();
  vi.spyOn(api, "auto").mockReturnValueOnce(get.promise);
  vi.mocked(api.requests).mockReturnValueOnce(refresh.promise);
  await click(button("Approve and get"));
  expect(api.requestAction).toHaveBeenCalledWith(1, "approve");
  expect(api.auto).toHaveBeenCalledWith({ kind: "movie", movies: [101] });
  expect(titles()).toEqual(["Film 2", "Film 3"]);
  await act(async () => { socket.onmessage({ data: JSON.stringify({ type: "status", seerrAutoFetch: true }) }); });
  expect(button("Approve only")).toBeUndefined();
  await act(async () => refresh.resolve(inbox(movie(4))));
  expect(button("Approve only")).toBeUndefined();
  expect(titles()).toEqual(["Film 4"]);
  await act(async () => get.resolve({ grabs: [], waitedMs: 0, message: "Already queued" }));
  expect(api.requests).toHaveBeenCalledTimes(2);
});

it("lets a new list correct the previous live auto-fetch setting", async () => {
  await act(async () => { socket.onmessage({ data: JSON.stringify({ type: "status", seerrAutoFetch: true }) }); });
  expect(button("Approve only")).toBeUndefined();
  vi.mocked(api.requests).mockResolvedValueOnce(inbox(movie(2)));
  await click(button("Decline"));
  expect(button("Approve only")).toBeDefined();
});

it.each(["before", "after"])("handles a failed refresh %s a newer list arrives", async (order) => {
  const failed = deferred<ReturnType<typeof inbox>>();
  const fresh = deferred<ReturnType<typeof inbox>>();
  vi.mocked(api.requests).mockReturnValueOnce(failed.promise).mockReturnValueOnce(fresh.promise);
  await click(button("Decline"));
  await click(button("Approve only"));
  expect(button("Approve and get").disabled).toBe(false);
  const fail = () => act(async () => failed.reject(new Error("offline")));
  if (order === "before") {
    await fail();
    expect(button("Approve and get").disabled).toBe(true);
    expect(button("Retry").disabled).toBe(true);
  }
  await act(async () => fresh.resolve(inbox(movie(3))));
  if (order === "after") await fail();
  expect(button("Approve and get").disabled).toBe(false);
  expect(button("Retry")).toBeUndefined();
});
