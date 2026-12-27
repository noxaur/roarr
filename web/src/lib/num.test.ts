import { describe, expect, it } from "vitest";
import { parseNum } from "./num";

describe("parseNum", () => {
  it("has no value for an empty or half-typed field", () => {
    for (const text of ["", "  ", "-", "1e", "Infinity"]) expect(parseNum(text, -10, 10), JSON.stringify(text)).toBeNull();
  });

  it("keeps fractions out of integer settings and allows them for file size", () => {
    expect(parseNum("1.5", 0, 10)).toBeNull();
    expect(parseNum("1.5", 0, 10, 0.5)).toBe(1.5);
  });

  it("clamps to min and max", () => {
    expect(parseNum("-1", 0, 63)).toBe(0);
    expect(parseNum("99", 0, 63)).toBe(63);
    expect(parseNum("1e999", 0, 63)).toBeNull();
    expect(parseNum("1000000", 0)).toBe(1000000);
  });
});
