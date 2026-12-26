import { describe, expect, it } from "vitest";

import { defaultAllowImageGenerationForPlatform } from "../groupsImageGenerationDefaults";

describe("group image generation create defaults", () => {
  it("defaults image generation on for Grok and the Gemini family only", () => {
    expect(defaultAllowImageGenerationForPlatform("grok")).toBe(true);
    expect(defaultAllowImageGenerationForPlatform("gemini")).toBe(true);
    expect(defaultAllowImageGenerationForPlatform("antigravity")).toBe(true);
  });

  it("keeps other platforms at the requested value", () => {
    for (const platform of ["openai", "anthropic", "composite", "seedace", "kimi", ""]) {
      expect(defaultAllowImageGenerationForPlatform(platform)).toBe(false);
    }
  });
});