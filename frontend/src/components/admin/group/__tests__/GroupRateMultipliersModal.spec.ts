import { mount, flushPromises } from "@vue/test-utils";
import { describe, expect, it, vi, beforeEach } from "vitest";

import GroupRateMultipliersModal from "../GroupRateMultipliersModal.vue";

const getGroupRateMultipliers = vi.fn();

const { batchSet, usersList, appError } = vi.hoisted(() => ({
  batchSet: vi.fn(),
  usersList: vi.fn(),
  appError: vi.fn(),
}));

vi.mock("@/api/admin", () => ({
  adminAPI: {
    groups: {
      getGroupRateMultipliers: (...args: unknown[]) => getGroupRateMultipliers(...args),
      batchSetGroupRateMultipliers: (...args: unknown[]) => batchSet(...args),
    },
    users: { list: (...args: unknown[]) => usersList(...args) },
  },
}));

vi.mock("@/stores/app", () => ({
  useAppStore: () => ({ showError: appError, showSuccess: vi.fn() }),
}));

vi.mock("vue-i18n", async () => {
  const actual = await vi.importActual<typeof import("vue-i18n")>("vue-i18n");
  return {
    ...actual,
    useI18n: () => ({ t: (key: string, fallback?: string) => fallback ?? key }),
  };
});

function deferred<T>() {
  let resolve!: (v: T) => void;
  const promise = new Promise<T>(r => (resolve = r));
  return { promise, resolve };
}

const makeGroup = (id: number) =>
  ({ id, name: `group-${id}`, platform: "openai", rate_multiplier: 1, rpm_limit: 0 }) as any;

const entry = (userId: number, email: string, rate: number) => ({
  user_id: userId,
  user_email: email,
  user_name: email,
  user_notes: "",
  user_status: "active",
  rate_multiplier: rate,
  rpm_override: null,
});

const stubs = { BaseDialog: { template: "<div><slot /></div>" } };

beforeEach(() => {
  getGroupRateMultipliers.mockReset();
});

describe("GroupRateMultipliersModal load guard", () => {
  it("shows the entries of the latest group load", async () => {
    getGroupRateMultipliers.mockResolvedValueOnce([entry(1, "only@example.com", 2)]);
    const wrapper = mount(GroupRateMultipliersModal, {
      props: { show: false, group: makeGroup(1) },
      global: { stubs },
    });
    await wrapper.setProps({ show: true });
    await flushPromises();
    expect(wrapper.text()).toContain("only@example.com");
  });

  it("ignores a slow response from a previous load", async () => {
    const first = deferred<any[]>();
    const second = deferred<any[]>();
    getGroupRateMultipliers
      .mockReturnValueOnce(first.promise)
      .mockReturnValueOnce(second.promise);

    const wrapper = mount(GroupRateMultipliersModal, {
      props: { show: false, group: makeGroup(1) },
      global: { stubs },
    });
    // load #1 for group 1 (slow)
    await wrapper.setProps({ show: true });
    // close and reopen for group 2 (load #2)
    await wrapper.setProps({ show: false });
    await wrapper.setProps({ show: true, group: makeGroup(2) });

    second.resolve([entry(2, "fresh@example.com", 3)]);
    await flushPromises();
    first.resolve([entry(1, "stale@example.com", 9)]);
    await flushPromises();

    expect(wrapper.text()).toContain("fresh@example.com");
    expect(wrapper.text()).not.toContain("stale@example.com");
  });
});

describe("GroupRateMultipliersModal validation and cleanup (V09-T60 / AC161)", () => {
  const user = { id: 9, email: "u@example.com", username: "u", notes: "", status: "active" } as any;

  const mountOpen = async (entries: any[] = []) => {
    getGroupRateMultipliers.mockResolvedValueOnce(entries);
    const wrapper = mount(GroupRateMultipliersModal, {
      props: { show: false, group: makeGroup(1) },
      global: { stubs },
    });
    await wrapper.setProps({ show: true });
    await flushPromises();
    return wrapper;
  };

  beforeEach(() => {
    batchSet.mockReset();
    appError.mockReset();
    usersList.mockReset().mockResolvedValue({ items: [] });
  });

  it.each([0, -1])("does not add a rate multiplier of %s", async (rate) => {
    const wrapper = await mountOpen();
    const vm = wrapper.vm as any;
    vm.selectedUser = user;
    vm.newRate = rate;
    await wrapper.vm.$nextTick();
    const addButton = wrapper.findAll("button").find(b => b.text() === "common.add");
    expect(addButton!.attributes("disabled")).toBeDefined();
    vm.handleAddLocal();
    expect(vm.localEntries).toHaveLength(0);
  });

  it("does not add an empty rate and keeps the add button disabled", async () => {
    const wrapper = await mountOpen();
    const vm = wrapper.vm as any;
    vm.selectedUser = user;
    vm.newRate = "";
    await wrapper.vm.$nextTick();
    vm.handleAddLocal();
    expect(vm.localEntries).toHaveLength(0);
  });

  it("rejects a zero edit and reverts the input instead of writing 0", async () => {
    const wrapper = await mountOpen([entry(1, "a@example.com", 2)]);
    const vm = wrapper.vm as any;
    const input = wrapper.find("tbody input");
    (input.element as HTMLInputElement).value = "0";
    await input.trigger("change");
    expect(vm.localEntries[0].rate_multiplier).toBe(2);
    expect((input.element as HTMLInputElement).value).toBe("2");
    expect(appError).toHaveBeenCalledWith("admin.groups.invalidRateMultiplier");
  });

  it("rejects a negative edit", async () => {
    const wrapper = await mountOpen([entry(1, "a@example.com", 2)]);
    const vm = wrapper.vm as any;
    const input = wrapper.find("tbody input");
    (input.element as HTMLInputElement).value = "-1";
    await input.trigger("change");
    expect(vm.localEntries[0].rate_multiplier).toBe(2);
  });

  it("treats an emptied edit as clearing the override, not as 0", async () => {
    const wrapper = await mountOpen([entry(1, "a@example.com", 2)]);
    const vm = wrapper.vm as any;
    const input = wrapper.find("tbody input");
    (input.element as HTMLInputElement).value = "";
    await input.trigger("change");
    expect(vm.localEntries[0].rate_multiplier).toBeNull();
    expect(appError).not.toHaveBeenCalled();
  });

  it("rejects a direct handleSave call that carries an invalid rate", async () => {
    const wrapper = await mountOpen([entry(1, "a@example.com", 2)]);
    const vm = wrapper.vm as any;
    vm.localEntries[0].rate_multiplier = 0;
    await vm.handleSave();
    expect(batchSet).not.toHaveBeenCalled();
    expect(appError).toHaveBeenCalledWith("admin.groups.invalidRateMultiplier");
  });

  it("saves valid rates through handleSave", async () => {
    batchSet.mockResolvedValueOnce({});
    const wrapper = await mountOpen([entry(1, "a@example.com", 2)]);
    const vm = wrapper.vm as any;
    vm.localEntries[0].rate_multiplier = 1.5;
    await vm.handleSave();
    expect(batchSet).toHaveBeenCalledWith(1, [{ user_id: 1, rate_multiplier: 1.5 }]);
  });

  it("removes the document click listener on unmount", async () => {
    const removeSpy = vi.spyOn(document, "removeEventListener");
    const wrapper = await mountOpen();
    wrapper.unmount();
    expect(removeSpy).toHaveBeenCalledWith("click", expect.any(Function));
    removeSpy.mockRestore();
  });

  it("cancels a pending user search on unmount", async () => {
    const wrapper = await mountOpen();
    await wrapper.find('input[type="text"]').setValue("abc");
    wrapper.unmount();
    await new Promise(r => setTimeout(r, 350));
    expect(usersList).not.toHaveBeenCalled();
  });

  it("drops a late search response that arrives after unmount", async () => {
    const pending = deferred<any>();
    usersList.mockReturnValueOnce(pending.promise);
    const wrapper = await mountOpen();
    const vm = wrapper.vm as any;
    await wrapper.find('input[type="text"]').setValue("abc");
    await new Promise(r => setTimeout(r, 350));
    expect(usersList).toHaveBeenCalledTimes(1);
    wrapper.unmount();
    pending.resolve({ items: [user] });
    await flushPromises();
    expect(vm.searchResults).toEqual([]);
    expect(vm.showDropdown).toBe(false);
  });

  it("drops a late load response that arrives after unmount", async () => {
    const pending = deferred<any[]>();
    getGroupRateMultipliers.mockReset().mockReturnValueOnce(pending.promise);
    const wrapper = mount(GroupRateMultipliersModal, {
      props: { show: false, group: makeGroup(1) },
      global: { stubs },
    });
    await wrapper.setProps({ show: true });
    const vm = wrapper.vm as any;
    wrapper.unmount();
    pending.resolve([entry(1, "late@example.com", 3)]);
    await flushPromises();
    expect(vm.localEntries).toEqual([]);
    expect(vm.loading).toBe(true);
  });
});

describe("GroupRateMultipliersModal stale async after close, clear or reopen (V09-T60 / AC161)", () => {
  const staleUser = { id: 9, email: "u@example.com", username: "u", notes: "", status: "active" } as any;

  beforeEach(() => {
    appError.mockReset();
    usersList.mockReset().mockResolvedValue({ items: [] });
  });

  const mountOpen = async (entries: any[] = []) => {
    getGroupRateMultipliers.mockResolvedValueOnce(entries);
    const wrapper = mount(GroupRateMultipliersModal, {
      props: { show: false, group: makeGroup(1) },
      global: { stubs },
    });
    await wrapper.setProps({ show: true });
    await flushPromises();
    return wrapper;
  };

  it("drops a pending search timer when the modal closes", async () => {
    const wrapper = await mountOpen();
    await wrapper.find('input[type="text"]').setValue("abc");
    await wrapper.setProps({ show: false });
    await new Promise(r => setTimeout(r, 350));
    expect(usersList).not.toHaveBeenCalled();
  });

  it("drops a slow search response that returns after the input is cleared", async () => {
    const pending = deferred<any>();
    usersList.mockReturnValueOnce(pending.promise);
    const wrapper = await mountOpen();
    const vm = wrapper.vm as any;
    const input = wrapper.find('input[type="text"]');
    await input.setValue("abc");
    await new Promise(r => setTimeout(r, 350));
    expect(usersList).toHaveBeenCalledTimes(1);
    await input.setValue("");
    pending.resolve({ items: [staleUser] });
    await flushPromises();
    expect(vm.searchResults).toEqual([]);
    expect(vm.showDropdown).toBe(false);
  });

  it("drops a slow search response from the previous open after reopening", async () => {
    const pending = deferred<any>();
    usersList.mockReturnValueOnce(pending.promise);
    const wrapper = await mountOpen();
    const vm = wrapper.vm as any;
    await wrapper.find('input[type="text"]').setValue("abc");
    await new Promise(r => setTimeout(r, 350));
    expect(usersList).toHaveBeenCalledTimes(1);
    await wrapper.setProps({ show: false });
    getGroupRateMultipliers.mockResolvedValueOnce([]);
    await wrapper.setProps({ show: true });
    await flushPromises();
    pending.resolve({ items: [staleUser] });
    await flushPromises();
    expect(vm.searchResults).toEqual([]);
    expect(vm.showDropdown).toBe(false);
  });

  it("drops a slow load that returns after the modal closed", async () => {
    const pending = deferred<any[]>();
    getGroupRateMultipliers.mockReset().mockReturnValueOnce(pending.promise);
    const wrapper = mount(GroupRateMultipliersModal, {
      props: { show: false, group: makeGroup(1) },
      global: { stubs },
    });
    await wrapper.setProps({ show: true });
    const vm = wrapper.vm as any;
    await wrapper.setProps({ show: false });
    pending.resolve([entry(1, "late@example.com", 3)]);
    await flushPromises();
    expect(vm.localEntries).toEqual([]);
    expect(vm.loading).toBe(false);
  });
});
