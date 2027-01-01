import { concreteModelID } from "@/lib/runtime-model-id";
import type { RuntimeModelsResponse } from "@/types/runtime";

import { buildRuntimeUrl, fetchRuntimeJson } from "./shared";

export async function listRuntimeModels(): Promise<RuntimeModelsResponse> {
  const catalog = await fetchRuntimeJson<RuntimeModelsResponse>(buildRuntimeUrl("/api/runtime/models"));
  // Older servers exposed capability keys in pickers shared by chat, teams and schedules.
  const providers = catalog.providers.map((provider) => {
    const models = (provider.models ?? []).map(concreteModelID).filter(Boolean);
    return { ...provider, models, model_count: models.length, default_model: concreteModelID(provider.default_model) };
  });
  return {
    ...catalog, providers, default_model: concreteModelID(catalog.default_model),
    count: providers.reduce((total, provider) => total + provider.model_count, 0),
  };
}
