import { mount, flushPromises } from "@vue/test-utils";
import { beforeEach, describe, expect, it, vi } from "vitest";

import GroupRPMOverridesModal from "../GroupRPMOverridesModal.vue";

const getGroupRPMOverrides = vi.fn();

const { batchSet, usersList, appError } = vi.hoisted(() => ({
  batchSet: vi.fn(),
  usersList: vi.fn(),
  appError: vi.fn(),
}));

vi.mock("@/api/admin", () => ({
  adminAPI: {
    groups: {
      getGroupRPMOverrides: (...args: unknown[]) => getGroupRPMOverrides(...args),
      batchSetGroupRPMOverrides: (...args: unknown[]) => batchSet(...args),
      clearGroupRPMOverrides: vi.fn(),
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
  let reject!: (e: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const makeGroup = (id: number) =>
  ({ id, name: `group-${id}`, platform: "openai", rate_multiplier: 1, rpm_limit: 0 }) as any;

const entry = (userId: number, email: string, rpm: number) => ({
  user_id: userId,
  user_email: email,
  user_name: email,
  user_notes: "",
  user_status: "active",
  rpm_override: rpm,
});

const stubs = { BaseDialog: { template: "<div><slot /></div>" } };

beforeEach(() => {
  getGroupRPMOverrides.mockReset();
});

describe("GroupRPMOverridesModal load guard (V09-R52 / AC142)", () => {
  it("shows the entries of the latest group load", async () => {
    getGroupRPMOverrides.mockResolvedValueOnce([entry(1, "only@example.com", 60)]);
    const wrapper = mount(GroupRPMOverridesModal, {
      props: { show: false, group: makeGroup(1) },
      global: { stubs },
    });
    await wrapper.setProps({ show: true });
    await flushPromises();
    expect(wrapper.text()).toContain("only@example.com");
    // The RPM value lives in a bound input, so text() never sees it.
    const rowInput = wrapper.find('tbody input[type="number"]')
    expect((rowInput.element as HTMLInputElement).value).toBe("60");
  });

  it("ignores a slow response from a previous group", async () => {
    const first = deferred<any[]>();
    const second = deferred<any[]>();
    getGroupRPMOverrides
      .mockReturnValueOnce(first.promise)
      .mockReturnValueOnce(second.promise);

    const wrapper = mount(GroupRPMOverridesModal, {
      props: { show: false, group: makeGroup(1) },
      global: { stubs },
    });
    await wrapper.setProps({ show: true });
    await wrapper.setProps({ show: false });
    await wrapper.setProps({ show: true, group: makeGroup(2) });

    second.resolve([entry(2, "fresh@example.com", 120)]);
    await flushPromises();
    first.resolve([entry(1, "stale@example.com", 999)]);
    await flushPromises();

    expect(wrapper.text()).toContain("fresh@example.com");
    expect(wrapper.text()).not.toContain("stale@example.com");
  });

  it("ignores a stale failure so a real load error still reports once", async () => {
    const first = deferred<any[]>();
    const second = deferred<any[]>();
    getGroupRPMOverrides
      .mockReturnValueOnce(first.promise)
      .mockReturnValueOnce(second.promise);

    const wrapper = mount(GroupRPMOverridesModal, {
      props: { show: false, group: makeGroup(1) },
      global: { stubs },
    });
    await wrapper.setProps({ show: true });
    await wrapper.setProps({ show: false });
    await wrapper.setProps({ show: true, group: makeGroup(2) });

    second.resolve([entry(2, "fresh@example.com", 120)]);
    await flushPromises();
    // The superseded request fails late; the fresh list must survive untouched.
    first.reject(new Error("stale failure"));
    await flushPromises();

    expect(wrapper.text()).toContain("fresh@example.com");
    expect(getGroupRPMOverrides).toHaveBeenCalledTimes(2);
  });
});

describe("GroupRPMOverridesModal validation and cleanup (V09-T60 / AC162)", () => {
  const user = { id: 9, email: "u@example.com", username: "u", notes: "", status: "active" } as any;

  const mountOpen = async (entries: any[] = []) => {
    getGroupRPMOverrides.mockResolvedValueOnce(entries);
    const wrapper = mount(GroupRPMOverridesModal, {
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

  it.each([-1, 1.5, Number.NaN])("does not add an RPM override of %s", async (rpm) => {
    const wrapper = await mountOpen();
    const vm = wrapper.vm as any;
    vm.selectedUser = user;
    vm.newRpm = rpm;
    await wrapper.vm.$nextTick();
    vm.handleAddLocal();
    expect(vm.localEntries).toHaveLength(0);
  });

  it("accepts 0 as a legal RPM override", async () => {
    const wrapper = await mountOpen();
    const vm = wrapper.vm as any;
    vm.selectedUser = user;
    vm.newRpm = 0;
    await wrapper.vm.$nextTick();
    vm.handleAddLocal();
    expect(vm.localEntries).toHaveLength(1);
    expect(vm.localEntries[0].rpm_override).toBe(0);
  });

  it("does not add an empty RPM override", async () => {
    const wrapper = await mountOpen();
    const vm = wrapper.vm as any;
    vm.selectedUser = user;
    vm.newRpm = null;
    await wrapper.vm.$nextTick();
    vm.handleAddLocal();
    expect(vm.localEntries).toHaveLength(0);
  });

  it.each(["-1", "12.5", "1e3"])("rejects the edited RPM value %s and keeps the previous one", async (raw) => {
    const wrapper = await mountOpen([entry(1, "a@example.com", 60)]);
    const vm = wrapper.vm as any;
    const input = wrapper.find("tbody input");
    (input.element as HTMLInputElement).value = raw;
    await input.trigger("change");
    expect(vm.localEntries[0].rpm_override).toBe(60);
    expect((input.element as HTMLInputElement).value).toBe("60");
    expect(appError).toHaveBeenCalledWith("admin.groups.invalidRpmOverride");
  });

  it("rejects an emptied edit instead of silently keeping or zeroing it", async () => {
    const wrapper = await mountOpen([entry(1, "a@example.com", 60)]);
    const vm = wrapper.vm as any;
    const input = wrapper.find("tbody input");
    (input.element as HTMLInputElement).value = "";
    await input.trigger("change");
    expect(vm.localEntries[0].rpm_override).toBe(60);
    expect(appError).toHaveBeenCalledWith("admin.groups.invalidRpmOverride");
  });

  it("accepts 0 as an edited RPM override", async () => {
    const wrapper = await mountOpen([entry(1, "a@example.com", 60)]);
    const vm = wrapper.vm as any;
    const input = wrapper.find("tbody input");
    (input.element as HTMLInputElement).value = "0";
    await input.trigger("change");
    expect(vm.localEntries[0].rpm_override).toBe(0);
  });

  it("rejects a direct handleSave call that carries a decimal RPM", async () => {
    const wrapper = await mountOpen([entry(1, "a@example.com", 60)]);
    const vm = wrapper.vm as any;
    vm.localEntries[0].rpm_override = 1.5;
    await vm.handleSave();
    expect(batchSet).not.toHaveBeenCalled();
    expect(appError).toHaveBeenCalledWith("admin.groups.invalidRpmOverride");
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
    getGroupRPMOverrides.mockReset().mockReturnValueOnce(pending.promise);
    const wrapper = mount(GroupRPMOverridesModal, {
      props: { show: false, group: makeGroup(1) },
      global: { stubs },
    });
    await wrapper.setProps({ show: true });
    const vm = wrapper.vm as any;
    wrapper.unmount();
    pending.resolve([entry(1, "late@example.com", 60)]);
    await flushPromises();
    expect(vm.localEntries).toEqual([]);
  });
});
describe("GroupRPMOverridesModal stale async after close, clear or reopen (V09-T60 / AC162)", () => {
  const staleUser = { id: 9, email: "u@example.com", username: "u", notes: "", status: "active" } as any;

  beforeEach(() => {
    appError.mockReset();
    usersList.mockReset().mockResolvedValue({ items: [] });
  });

  const mountOpen = async (entries: any[] = []) => {
    getGroupRPMOverrides.mockResolvedValueOnce(entries);
    const wrapper = mount(GroupRPMOverridesModal, {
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
    getGroupRPMOverrides.mockResolvedValueOnce([]);
    await wrapper.setProps({ show: true });
    await flushPromises();
    pending.resolve({ items: [staleUser] });
    await flushPromises();
    expect(vm.searchResults).toEqual([]);
    expect(vm.showDropdown).toBe(false);
  });

  it("drops a slow load that returns after the modal closed", async () => {
    const pending = deferred<any[]>();
    getGroupRPMOverrides.mockReset().mockReturnValueOnce(pending.promise);
    const wrapper = mount(GroupRPMOverridesModal, {
      props: { show: false, group: makeGroup(1) },
      global: { stubs },
    });
    await wrapper.setProps({ show: true });
    const vm = wrapper.vm as any;
    await wrapper.setProps({ show: false });
    pending.resolve([entry(1, "late@example.com", 60)]);
    await flushPromises();
    expect(vm.localEntries).toEqual([]);
    expect(vm.loading).toBe(false);
  });
});
