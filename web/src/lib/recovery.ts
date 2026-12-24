import type { LivePlan } from "./releases";
import type { SearchState } from "./useSearch";

export function searchAdvice(search: Pick<SearchState, "done" | "errored" | "indexers">, plan: LivePlan) {
  if (search.errored) return { message: "Search interrupted. Results may be incomplete.", action: "retry" };
  if (!search.done || !plan.missing.length) return;
  if (plan.picks.length) return { message: "Only part of your selection is available.", action: "partial" };
  const indexers = [...search.indexers.values()];
  if (indexers.length && indexers.every((i) => i.disabled)) return { message: "All indexers are disabled in Prowlarr.", action: "retry" };
  const errors = indexers.filter((i) => i.errors.length);
  if (errors.length) return { message: errors.length === 1 ? "1 indexer reported an error." : `${errors.length} indexers reported errors.`, action: "retry" };
  if (plan.all.length && plan.all.every((r) => r.rejected)) {
    const reason = plan.all[0].reasons?.find((why) => plan.all.every((r) => r.reasons?.includes(why)));
    const count = plan.all.length;
    const summary = count === 1 ? "1 release rejected" : `${count} releases rejected`;
    return { message: reason ? `${summary} · ${reason}` : summary, action: "review" };
  }
  if (plan.all.length) return { message: "No automatic pick for this selection.", action: "choose" };
  return { message: "No matching releases found.", action: "empty" };
}
