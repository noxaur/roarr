// @vitest-environment happy-dom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { ConfirmProvider } from "@/components/Confirm";
import * as kit from "@/components/kit";
import { api } from "@/lib/api";
import { Router } from "@/lib/router";
import { StoreProvider } from "@/lib/store";
import { ActivityPage } from "./Activity";

const active = { id: "a", downloadId: "AA", title: "Aurora", status: "downloading", progress: 0.4 };
const queued = { id: "b", downloadId: "BB", title: "Nightfall", status: "queued", progress: 0 };
const socket = { onmessage: vi.fn(), onclose: vi.fn(), close: vi.fn() };
const send = (message: object) => act(() => {
  socket.onmessage({ data: JSON.stringify(message) });
});
let root: ReturnType<typeof createRoot>;

beforeEach(async () => {
  vi.stubGlobal("WebSocket", vi.fn(() => socket));
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  root = createRoot(document.body.appendChild(document.createElement("div")));
  await act(async () => root.render(
    <Router><StoreProvider><ConfirmProvider><ActivityPage /></ConfirmProvider></StoreProvider></Router>,
  ));
});

afterEach(() => {
  act(() => root.unmount());
  document.body.replaceChildren();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it("renders only the changed progress bar when the live queue is reordered", async () => {
  const bar = vi.spyOn(kit, "Bar");
  await send({ type: "activity", items: [active, queued] });
  expect(bar).toHaveBeenCalledTimes(2);
  const menu = document.querySelector('[aria-label="More for Nightfall"]');
  expect(menu).not.toBeNull();
  bar.mockClear();
  await send({ type: "activity", items: [queued, { ...active, progress: 0.8 }] });
  expect(bar.mock.calls.map(([props]) => props.label)).toEqual(["Aurora"]);
  expect(document.querySelector('[aria-label="Aurora"]')?.getAttribute("aria-valuenow")).toBe("80");
  expect(document.querySelector('button[aria-label^="More for"]')).toBe(menu);
});

it("updates badges and failed checks without redrawing other pending downloads", async () => {
  const native = { ...queued, id: "c", downloadId: "CC", title: "Dawn", source: "roarr" };
  await send({ type: "activity", items: [active, queued, native] });
  const verify = (check: object) => send({ type: "verify", enabled: true, items: [
    { hash: "aa", title: active.title, ...check }, { hash: "bb", state: "pending" },
    { hash: "cc", title: native.title, source: "roarr", state: "pending", verdict: { level: "skip" } },
  ] });
  await verify({ state: "pending" });
  expect(document.querySelector('[aria-label="Dawn: Check pending"]')).not.toBeNull();
  const bar = vi.spyOn(kit, "Bar");
  await verify({ state: "pending" });
  expect(bar).not.toHaveBeenCalled();
  await verify({ state: "done", verdict: { level: "warn" } });
  expect(document.querySelector('[aria-label="Aurora: Check warns"]')).not.toBeNull();
  expect(bar.mock.calls.map(([props]) => props.label)).toEqual(["Aurora"]);
  bar.mockClear();
  await verify({ state: "done", verdict: { level: "fail", summary: "Wrong file" } });
  expect(document.body.textContent).toContain("Wrong file");
  expect(document.querySelector('[aria-label="Aurora: Check warns"]')).toBeNull();
  await verify({ state: "done", verdict: { level: "fail", summary: "Missing audio" } });
  expect(document.body.textContent).toContain("Missing audio");
  expect(bar).not.toHaveBeenCalled();
  await verify({ source: "roarr", state: "pending", verdict: { level: "skip" } });
  expect(document.querySelector('[aria-label="Aurora: Check pending"]')).not.toBeNull();
  await verify({ state: "done", verdict: { level: "pass" } });
  expect(document.querySelector('[aria-label="Aurora: Check pending"]')).toBeNull();
});

it("keeps rows idle across library updates and retries with the latest movie after reconnect", async () => {
  const movie = { key: "movie:1", kind: "movie", id: 1, title: active.title, tmdbId: 11 };
  await send({ type: "snapshot", etag: "a", items: [movie] });
  await send({ type: "activity", items: [{ ...active, kind: "movie", href: "/movie/1", status: "failed" }, queued] });
  const bar = vi.spyOn(kit, "Bar");
  const stale = socket.onmessage;
  await act(() => {
    socket.onclose();
    window.dispatchEvent(new Event("online"));
  });
  await send({ type: "snapshot", etag: "b", items: [{ ...movie, tmdbId: 22 }] });
  await send({ type: "patch", from: "b", etag: "c", upsert: [{ ...movie, tmdbId: 33 }], remove: [] });
  await act(() => stale({ data: JSON.stringify({ type: "snapshot", etag: "a", items: [movie] }) }));
  expect(bar).not.toHaveBeenCalled();

  vi.spyOn(api, "removeActivity").mockResolvedValue({ ok: true });
  vi.spyOn(api, "auto").mockResolvedValue({ grabs: [], message: "Nothing left", waitedMs: 0 });
  vi.spyOn(api, "refreshActivity").mockResolvedValue({ ok: true });
  const retry = document.querySelector<HTMLButtonElement>('[aria-label="Try another release for Aurora"]')!;
  await act(async () => retry.click());
  const confirm = [...document.querySelectorAll("button")].find((b) => b.textContent === "Remove and pick again")!;
  await act(async () => confirm.click());
  expect(api.auto).toHaveBeenCalledWith({ kind: "movie", movies: [33] });

  await send({ type: "patch", from: "c", etag: "d", upsert: [], remove: [movie.key] });
  await act(async () => retry.click());
  expect(document.querySelector('[role="alertdialog"]')).toBeNull();
  expect(api.removeActivity).toHaveBeenCalledOnce();
});
