import type { GroupPlatform } from "@/types";

export type ModelsListCandidatesMode = "create" | "edit";

export interface ModelsListCandidatesRequest {
  mode: ModelsListCandidatesMode;
  groupID: number;
  platform: GroupPlatform;
}

export interface ModelsListCandidatesTracker {
  next(request: ModelsListCandidatesRequest): number;
  isCurrent(requestID: number, request: ModelsListCandidatesRequest): boolean;
  cancel(mode: ModelsListCandidatesMode): void;
}

export const createModelsListCandidatesTracker = (): ModelsListCandidatesTracker => {
  let currentRequestID = 0;
  const currentByMode: Partial<Record<ModelsListCandidatesMode, {
    id: number;
    request: ModelsListCandidatesRequest;
  }>> = {};

  return {
    next(request) {
      currentRequestID += 1;
      currentByMode[request.mode] = {
        id: currentRequestID,
        request: { ...request },
      };
      return currentRequestID;
    },
    cancel(mode) {
      // Drops the pending request for this mode so a response that arrives
      // after the dialog closed cannot write into the form state.
      delete currentByMode[mode];
    },
    isCurrent(requestID, request) {
      const current = currentByMode[request.mode];
      return (
        current?.id === requestID &&
        current.request.groupID === request.groupID &&
        current.request.platform === request.platform
      );
    },
  };
};
