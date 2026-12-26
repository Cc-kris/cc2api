import { describe, expect, it } from "vitest";

import {
  isValidRateMultiplier,
  isValidRpmOverride,
  parseRateInput,
  parseRpmInput,
} from "../groupOverrideValidation";

describe("isValidRateMultiplier (V09-AC161)", () => {
  it.each([0.001, 1, 2.5, 1000])("accepts finite positive %s", (v) => {
    expect(isValidRateMultiplier(v)).toBe(true);
  });

  it.each([0, -0, -1, Number.NaN, Number.POSITIVE_INFINITY, Number.NEGATIVE_INFINITY, null, undefined, "", "2"])(
    "rejects %s",
    (v) => {
      expect(isValidRateMultiplier(v)).toBe(false);
    },
  );
});

describe("parseRateInput (V09-AC161)", () => {
  it("maps an empty field to null so the override is cleared, not zeroed", () => {
    expect(parseRateInput("")).toBeNull();
    expect(parseRateInput("   ")).toBeNull();
  });

  it("parses finite positive text", () => {
    expect(parseRateInput("1.25")).toBe(1.25);
    expect(parseRateInput(" 3 ")).toBe(3);
  });

  it.each(["0", "-1", "NaN", "Infinity", "-Infinity", "1e400", "abc", "1x"])("rejects %s", (raw) => {
    expect(parseRateInput(raw)).toBeUndefined();
  });
});

describe("isValidRpmOverride (V09-AC162)", () => {
  it.each([0, 1, 60, 10000])("accepts non-negative integer %s", (v) => {
    expect(isValidRpmOverride(v)).toBe(true);
  });

  it.each([-1, 1.5, Number.NaN, Number.POSITIVE_INFINITY, null, undefined, "60"])("rejects %s", (v) => {
    expect(isValidRpmOverride(v)).toBe(false);
  });
});

describe("parseRpmInput (V09-AC162)", () => {
  it("keeps 0 as a legal value", () => {
    expect(parseRpmInput("0")).toBe(0);
    expect(parseRpmInput(" 42 ")).toBe(42);
  });

  it.each(["", "   ", "-1", "12.5", "1e3", "NaN", "Infinity", "1,000", "abc"])("rejects %s", (raw) => {
    expect(parseRpmInput(raw)).toBeUndefined();
  });
});
