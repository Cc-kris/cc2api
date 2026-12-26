import { mount } from "@vue/test-utils";
import { describe, expect, it, vi } from "vitest";
import { defineComponent, h, ref } from "vue";

import GroupI18nField from "../GroupI18nField.vue";
import {
  GROUP_I18N_LOCALES,
  cloneGroupI18n,
  pruneGroupI18n,
  type GroupI18nMap,
} from "../groupI18n";

vi.mock("vue-i18n", async () => {
  const actual = await vi.importActual<typeof import("vue-i18n")>("vue-i18n");
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key }),
  };
});

describe("groupI18n helpers", () => {
  it("limits the language list to the local zh/en/de/fr/ru locales", () => {
    expect([...GROUP_I18N_LOCALES]).toEqual(["zh", "en", "de", "fr", "ru"]);
  });

  it("drops blank fields and locales with no content on save", () => {
    const pruned = pruneGroupI18n({
      en: { name: "English", description: "   " },
      de: { name: "  ", description: "" },
      fr: {},
    });
    expect(pruned).toEqual({ en: { name: "English" } });
  });

  it("keeps non-blank text verbatim", () => {
    expect(pruneGroupI18n({ zh: { name: " 分组 " } })).toEqual({ zh: { name: " 分组 " } });
  });

  it("clones stored translations so edits do not mutate the loaded group", () => {
    const stored = { en: { name: "English" } };
    const copy = cloneGroupI18n(stored);
    copy.en.name = "changed";
    expect(stored.en.name).toBe("English");
    expect(cloneGroupI18n(undefined)).toEqual({});
  });
});

describe("GroupI18nField", () => {
  const mountHost = (initial: GroupI18nMap) => {
    const host = defineComponent({
      setup() {
        const model = ref<GroupI18nMap>(initial);
        return () => h(GroupI18nField, { id: "test-group", modelValue: model.value, "onUpdate:modelValue": (v: GroupI18nMap) => (model.value = v) });
      },
    });
    return mount(host);
  };

  it("renders one name and one description input per local language", () => {
    const wrapper = mountHost({});
    for (const locale of GROUP_I18N_LOCALES) {
      expect(wrapper.find(`#test-group-${locale}-name`).exists()).toBe(true);
      expect(wrapper.find(`#test-group-${locale}-description`).exists()).toBe(true);
    }
  });

  it("shows stored translations and emits the typed value", async () => {
    const onUpdate = vi.fn();
    const wrapper = mount(GroupI18nField, {
      props: {
        id: "test-group",
        modelValue: { en: { name: "English" } },
        "onUpdate:modelValue": onUpdate,
      },
    });
    expect((wrapper.find("#test-group-en-name").element as HTMLInputElement).value).toBe("English");

    await wrapper.find("#test-group-fr-name").setValue("Groupe");
    expect(onUpdate).toHaveBeenLastCalledWith({
      en: { name: "English" },
      fr: { name: "Groupe" },
    });
  });
});
