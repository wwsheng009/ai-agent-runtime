import { useSkillsMarket } from "@/hooks/use-skills-market";

import { SkillCatalogPanel } from "./skills/catalog";
import { HotReloadPanel } from "./skills/hot-reload";
import { SkillsStatsPanel } from "./skills/stats";

// 目录、统计、热重载分别加载，任一条失败只影响自身面板。
export function SkillsPage() {
  const market = useSkillsMarket();

  return (
    <div className="grid grid-cols-1 items-start gap-3 xl:grid-cols-[minmax(0,1.4fr)_minmax(0,1fr)]">
      <div className="min-w-0">
        <SkillCatalogPanel
          catalog={market.catalog}
          catalogCount={market.catalogCount}
          catalogStatus={market.catalogStatus}
          catalogError={market.catalogError}
          searchQuery={market.searchQuery}
          searchCategory={market.searchCategory}
          searchMode={market.searchMode}
          searchStatus={market.searchStatus}
          searchResult={market.searchResult}
          searchError={market.searchError}
          onSearch={market.runSearch}
          onClearSearch={market.clearSearch}
          onRefresh={market.refreshCatalog}
        />
      </div>
      <div className="min-w-0 space-y-3">
        <SkillsStatsPanel
          stats={market.stats}
          status={market.statsStatus}
          error={market.statsError}
          onRefresh={market.refreshStats}
        />
        <HotReloadPanel
          stats={market.hotReload}
          status={market.hotReloadStatus}
          error={market.hotReloadError}
          action={market.hotReloadAction}
          actionError={market.hotReloadActionError}
          policyDisabled={market.stats?.policy?.disableHotReload ?? null}
          suggestedDirs={market.stats?.skillDirs ?? []}
          onRefresh={market.refreshHotReload}
          onStart={market.startHotReloadDirs}
          onStop={market.stopHotReloading}
          onReload={market.reloadHotReloadNow}
        />
      </div>
    </div>
  );
}
