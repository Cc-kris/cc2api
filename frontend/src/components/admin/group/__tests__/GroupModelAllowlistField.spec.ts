import { mount } from "@vue/test-utils";
import { describe, expect, it, vi } from "vitest";
import { defineComponent, h, ref } from "vue";

import GroupModelAllowlistField from "../GroupModelAllowlistField.vue";
import {
  GROUP_MODEL_ALLOWLIST_KEY,
  allowlistToText,
  cloneGroupModelAllowlist,
  textToAllowlist,
} from "../groupModelAllowlist";

vi.mock("vue-i18n", async () => {
  const actual = await vi.importActual<typeof import("vue-i18n")>("vue-i18n");
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key }),
  };
});

describe("groupModelAllowlist helpers", () => {
  it("renders the stored patterns one per line", () => {
    expect(allowlistToText({ [GROUP_MODEL_ALLOWLIST_KEY]: ["gpt-5*", "*-mini"] })).toBe(
      "gpt-5*\n*-mini",
    );
    expect(allowlistToText({})).toBe("");
    expect(allowlistToText(undefined)).toBe("");
    expect(allowlistToText(null)).toBe("");
    expect(allowlistToText({ [GROUP_MODEL_ALLOWLIST_KEY]: [] })).toBe("");
  });

  it("drops blank lines, trims and dedupes on save", () => {
    expect(textToAllowlist(" gpt-5* \n\n  \n*-mini\ngpt-5*\n")).toEqual({
      [GROUP_MODEL_ALLOWLIST_KEY]: ["gpt-5*", "*-mini"],
    });
  });

  it("returns an empty map when nothing is left so the field can be cleared", () => {
    expect(textToAllowlist("")).toEqual({});
    expect(textToAllowlist("\n \n")).toEqual({});
  });

  it("clones stored patterns so edits do not mutate the loaded group", () => {
    const stored = { [GROUP_MODEL_ALLOWLIST_KEY]: ["gpt-5*"] };
    const copy = cloneGroupModelAllowlist(stored);
    copy[GROUP_MODEL_ALLOWLIST_KEY].push("*-mini");
    expect(stored[GROUP_MODEL_ALLOWLIST_KEY]).toEqual(["gpt-5*"]);
    expect(cloneGroupModelAllowlist(undefined)).toEqual({});
    expect(cloneGroupModelAllowlist({ [GROUP_MODEL_ALLOWLIST_KEY]: [] })).toEqual({});
  });
});

describe("GroupModelAllowlistField", () => {
  const mountHost = (initial: Record<string, string[]>) => {
    const host = defineComponent({
      setup() {
        const model = ref<Record<string, string[]>>(initial);
        return () =>
          h(GroupModelAllowlistField, {
            id: "test-group",
            modelValue: model.value,
            "onUpdate:modelValue": (v: Record<string, string[]>) => (model.value = v),
          });
      },
    });
    return mount(host);
  };

  it("shows stored patterns and is labelled for accessibility", () => {
    const wrapper = mountHost({ [GROUP_MODEL_ALLOWLIST_KEY]: ["gpt-5*", "*-mini"] });
    const textarea = wrapper.find("#test-group");
    expect(textarea.exists()).toBe(true);
    expect((textarea.element as HTMLTextAreaElement).value).toBe("gpt-5*\n*-mini");
    expect(textarea.attributes("aria-describedby")).toBe("test-group-model-allowlist-help");
    expect(wrapper.find("#test-group-model-allowlist-help").exists()).toBe(true);
  });

  it("emits the parsed patterns while typing", async () => {
    const onUpdate = vi.fn();
    const wrapper = mount(GroupModelAllowlistField, {
      props: { id: "test-group", modelValue: {}, "onUpdate:modelValue": onUpdate },
    });

    await wrapper.find("#test-group").setValue("gpt-5*\n\n*-mini\n");
    expect(onUpdate).toHaveBeenLastCalledWith({
      [GROUP_MODEL_ALLOWLIST_KEY]: ["gpt-5*", "*-mini"],
    });
  });

  it("emits an empty map when the textarea is cleared", async () => {
    const onUpdate = vi.fn();
    const wrapper = mount(GroupModelAllowlistField, {
      props: {
        id: "test-group",
        modelValue: { [GROUP_MODEL_ALLOWLIST_KEY]: ["gpt-5*"] },
        "onUpdate:modelValue": onUpdate,
      },
    });

    await wrapper.find("#test-group").setValue("");
    // An empty textarea clears the restriction: the edit payload sends {}, which the
    // backend normalizes to "no restriction".
    expect(onUpdate).toHaveBeenLastCalledWith({});
  });
});