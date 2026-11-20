import { describe, expect, it } from "vitest";

import {
  buildModelsListConfig,
  createModelsListState,
  hydrateModelsListState,
  invertModelsListSelection,
  moveModelsListItem,
  selectAllModelsListItems,
  setModelsListCandidates,
  setModelsListEnabled,
  toggleModelsListItem,
} from "../groupsModelsList";

describe("groupsModelsList", () => {
  it("selects all default candidates for a new disabled config", () => {
    const state = createModelsListState();

    setModelsListCandidates(state, ["gpt-5.5", "gpt-5.4"]);

    expect(state.enabled).toBe(false);
    expect(state.items).toEqual([
      { id: "gpt-5.5", selected: true },
      { id: "gpt-5.4", selected: true },
    ]);
  });

  it("keeps saved selections and marks new candidates as unselected when editing", () => {
    const state = createModelsListState({
      enabled: true,
      models: ["gpt-5.5", "gpt-5.4"],
    });

    setModelsListCandidates(state, ["gpt-5.4", "legacy-gpt", "gpt-5.5"]);

    expect(state.enabled).toBe(true);
    expect(state.items).toEqual([
      { id: "gpt-5.5", selected: true },
      { id: "gpt-5.4", selected: true },
      { id: "legacy-gpt", selected: false },
    ]);
  });

  it("preserves explicitly unselected saved candidates when candidates refresh", () => {
    const state = createModelsListState({
      enabled: true,
      models: ["gpt-5.5"],
    });

    setModelsListCandidates(state, ["gpt-5.5", "gpt-5.4"]);

    expect(state.items).toEqual([
      { id: "gpt-5.5", selected: true },
      { id: "gpt-5.4", selected: false },
    ]);
  });

  it("builds config with selected models in current display order", () => {
    const state = hydrateModelsListState({
      enabled: true,
      models: ["gpt-5.5", "gpt-5.4", "legacy-gpt"],
    }, ["gpt-5.5", "gpt-5.4", "legacy-gpt"]);

    toggleModelsListItem(state, "legacy-gpt");
    moveModelsListItem(state, 1, 0);

    expect(buildModelsListConfig(state)).toEqual({
      enabled: true,
      models: ["gpt-5.4", "gpt-5.5"],
    });
  });

  it("keeps selected models in payload even when disabled so reopening can restore choices", () => {
    const state = hydrateModelsListState({
      enabled: false,
      models: ["gpt-5.5"],
    }, ["gpt-5.5", "gpt-5.4"]);

    expect(buildModelsListConfig(state)).toEqual({
      enabled: false,
      models: ["gpt-5.5"],
    });
  });

  it("preserves saved models when candidates have not loaded yet", () => {
    const state = createModelsListState({
      enabled: true,
      models: ["gpt-5.5", "gpt-5.4"],
    });

    expect(buildModelsListConfig(state)).toEqual({
      enabled: true,
      models: ["gpt-5.5", "gpt-5.4"],
    });
  });

  it("selects all candidate models from the toolbar action", () => {
    const state = hydrateModelsListState({
      enabled: true,
      models: ["gpt-5.5"],
    }, ["gpt-5.5", "gpt-5.4", "gpt-5.4-mini"]);

    selectAllModelsListItems(state);

    expect(state.items).toEqual([
      { id: "gpt-5.5", selected: true },
      { id: "gpt-5.4", selected: true },
      { id: "gpt-5.4-mini", selected: true },
    ]);
  });

  it("inverts selected models from the toolbar action", () => {
    const state = hydrateModelsListState({
      enabled: true,
      models: ["gpt-5.5"],
    }, ["gpt-5.5", "gpt-5.4", "gpt-5.4-mini"]);

    invertModelsListSelection(state);

    expect(state.items).toEqual([
      { id: "gpt-5.5", selected: false },
      { id: "gpt-5.4", selected: true },
      { id: "gpt-5.4-mini", selected: true },
    ]);
  });
});

describe("groupsModelsList config emission", () => {
  it("keeps an intentionally empty enabled config empty on a name-only edit", () => {
    const state = hydrateModelsListState({ enabled: true, models: [] }, ["gpt-a", "gpt-b"]);

    expect(buildModelsListConfig(state)).toEqual({ enabled: true, models: [] });
  });

  it("does not revive saved entries when disabled with zero selected models", () => {
    const state = hydrateModelsListState({ enabled: true, models: ["gpt-a", "gpt-b"] }, ["gpt-a", "gpt-b"]);

    selectAllModelsListItems(state);
    invertModelsListSelection(state);
    setModelsListEnabled(state, false);

    expect(buildModelsListConfig(state)).toEqual({ enabled: false, models: [] });
  });

  it("emits the saved list when turning on with candidates still loading", () => {
    const state = createModelsListState({ enabled: false, models: ["gpt-a"] });

    setModelsListEnabled(state, true);

    expect(buildModelsListConfig(state)).toEqual({ enabled: true, models: ["gpt-a"] });
  });

  it("emits the visible defaults only after the user turns a clean list on", () => {
    const state = createModelsListState();
    setModelsListCandidates(state, ["gpt-a", "gpt-b"]);

    expect(buildModelsListConfig(state)).toEqual({ enabled: false, models: [] });

    setModelsListEnabled(state, true);

    expect(buildModelsListConfig(state)).toEqual({ enabled: true, models: ["gpt-a", "gpt-b"] });
  });

  it("does not materialize defaults for a disabled clean list", () => {
    const state = createModelsListState({ enabled: false, models: [] });
    setModelsListCandidates(state, ["gpt-a", "gpt-b"]);

    expect(buildModelsListConfig(state)).toEqual({ enabled: false, models: [] });
  });
});
