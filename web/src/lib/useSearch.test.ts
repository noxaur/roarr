import { describe, expect, it } from "vitest";
import { settleStreams, streamProgress } from "./useSearch";

describe("settleStreams", () => {
  it("is not done while a stream is open", () => {
    expect(settleStreams([])).toEqual({ done: false, errored: false });
    expect(settleStreams(["done", undefined])).toEqual({ done: false, errored: false });
    expect(settleStreams(["error", undefined])).toEqual({ done: false, errored: true });
  });

  it("is done when every stream finished cleanly", () => {
    expect(settleStreams(["done", "done"])).toEqual({ done: true, errored: false });
  });

  it("is errored, not done, when one of several streams ended in an error", () => {
    expect(settleStreams(["done", "error"])).toEqual({ done: false, errored: true });
  });
});

it("drops cancelled queries and failures without changing the surviving stream", () => {
  const indexer = { name: "A", queries: 1, answered: 1, errors: [] };
  const kept = { indexers: new Map([[9, indexer]]) };
  const dropped = { error: "connection lost", indexers: new Map([[9, { ...indexer, queries: 2, errors: ["timeout"] }]]) };
  const both = streamProgress([kept, dropped]);
  expect(both.error).toBe("connection lost");
  expect(both.indexers.get(9)).toMatchObject({ queries: 3, answered: 2, errors: ["timeout"] });
  const one = streamProgress([kept]);
  expect(one.error).toBeUndefined();
  expect(one.indexers.get(9)).toMatchObject({ queries: 1, answered: 1, errors: [] });
  expect(streamProgress([]).indexers.size).toBe(0);
});
