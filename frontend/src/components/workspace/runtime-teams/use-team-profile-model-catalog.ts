// 角色表单的「provider / model」建议来源：复用运行时模型目录，
// 拉取失败时静默降级为空列表（字段退化为自由输入），不阻塞表单。
import { useEffect, useState } from "react";

import {
  listRuntimeModels,
  type RuntimeModelProviderRecord,
} from "@/lib/runtime-api";

export type TeamProfileModelCatalog = {
  modelsFor: (provider: string) => string[];
  providers: string[];
};

function modelsOf(record: RuntimeModelProviderRecord | undefined) {
  if (!record) {
    return [] as string[];
  }
  const models = (record.models ?? []).filter(
    (model): model is string => typeof model === "string" && model.trim() !== "",
  );
  const defaultModel = record.default_model?.trim();
  if (defaultModel && !models.includes(defaultModel)) {
    return [defaultModel, ...models];
  }
  return models;
}

export function useTeamProfileModelCatalog(): TeamProfileModelCatalog {
  const [records, setRecords] = useState<RuntimeModelProviderRecord[]>([]);

  useEffect(() => {
    let cancelled = false;
    void (async () => {
      try {
        const response = await listRuntimeModels();
        if (!cancelled) {
          setRecords(response.providers ?? []);
        }
      } catch {
        if (!cancelled) {
          setRecords([]);
        }
      }
    })();
    return () => {
      cancelled = true;
    };
  }, []);

  return {
    providers: records.map((record) => record.name),
    modelsFor: (provider) =>
      modelsOf(records.find((record) => record.name === provider)),
  };
}
