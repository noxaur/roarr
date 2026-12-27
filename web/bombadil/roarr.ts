import { always, eventually, next } from "@antithesishq/bombadil";
import { actions, extract, weighted } from "@antithesishq/bombadil/browser";
import { clicks, lastAction } from "@antithesishq/bombadil/browser/defaults/actions";
import { defaultActions } from "@antithesishq/bombadil/browser/defaults";

export * from "@antithesishq/bombadil/browser/defaults/properties";

const mounted = extract(({ document }) => !!document.querySelector("main"));
export const shellRecovers = always(eventually(() => mounted.current).within(5, "seconds"));

const editing = extract(({ document }) => !!document.activeElement?.matches("input, textarea"));
const library = extract(({ document }) =>
  document.querySelector('main input[placeholder="Filter"]')?.checkVisibility() === true &&
  !document.querySelector('[role=dialog],[role=alertdialog],[role=menu]') &&
  !document.activeElement?.matches("input, textarea, select")
);
const libraryKeys = actions(() => [
  { PressKey: { code: 65, ctrl: true } },
  ...[32, 70, 71, 73, 74, 80, 86, 88].map(code => ({ PressKey: { code } })),
]).when(library);
const titleActions = clicks.filter(action => typeof action === "object" && "Click" in action &&
  /^(Get |Pick releases? manually|Season |Whole show|Selected episodes|Select |S\d+E\d+)/.test(
    action.Click.fingerprint.accessibleName ?? action.Click.fingerprint.textContent ?? ""
  ));
const shortcuts = actions(() => [27, 13, 38, 40, 68, 88, 191].map(code => ({ PressKey: { code } })));
const interactions = weighted([
  [16, defaultActions],
  [6, titleActions],
  [5, libraryKeys],
  [3, shortcuts],
  [1, { PressKey: { code: 75, ctrl: true } }],
  [4, actions(() => [{ TypeText: { text: { Regexp: "Dune|Andor|Severance|2023|missing" } } }]).when(editing)],
]);

export const explore = weighted([
  [1, interactions.when(mounted)],
  [1, actions(() => ["Wait"]).when(() => !mounted.current)],
]);

const shelf = extract(({ document }) => {
  const heading = document.querySelector("main h1")?.textContent ?? "";
  const kinds: Record<string, string> = { Shows: "tv", Movies: "movie" };
  const links = [...document.querySelectorAll<HTMLAnchorElement>("main a[data-sel]")];
  const keys = links.map(a => a.dataset.sel!);
  const selected = links.filter(a => a.ariaSelected === "true" || a.textContent?.endsWith(", selected")).length;
  const filters = [...document.querySelectorAll("main button[title][aria-pressed]")];
  return {
    unique: new Set(keys).size === keys.length,
    targets: links.every(a => a.getAttribute("href") === "/" + a.dataset.sel!.replace(":", "/")),
    scoped: !kinds[heading] || keys.every(key => key.startsWith(kinds[heading] + ":")),
    active: !document.querySelector('input[placeholder="Filter"]') || filters.filter(b => b.ariaPressed === "true").length === 1,
    selected,
    visible: links.length,
    count: Number(document.querySelector("[data-selection-bar] b")?.textContent ?? 0),
  };
});
export const uniqueTitles = always(() => shelf.current.unique);
export const linksOpenTheirTitle = always(() => shelf.current.targets);
export const shelfMatchesSection = always(() => shelf.current.scoped);
export const oneLibraryFilter = always(() => shelf.current.active);
// Filtering can hide a selected title without clearing it.
export const selectionIncludesVisibleTitles = always(() => shelf.current.selected <= shelf.current.count);

export const selectAllCoversShelf = always(() => {
  const action = lastAction.current;
  if (!library.current || !action || typeof action !== "object" || !("PressKey" in action)) return true;
  const { code, ctrl } = action.PressKey;
  return code !== 65 || !ctrl || shelf.current.selected === shelf.current.visible;
});

const viewRadio = extract(({ document }) => document.activeElement?.matches('[aria-label="View"] [role=radio]') === true);
export const spaceStaysOnViewRadio = always(() => !library.current || !viewRadio.current || next(() => {
  const action = lastAction.current;
  return !action || typeof action !== "object" || !("PressKey" in action) || action.PressKey.code !== 32 || viewRadio.current;
}));

const episodes = extract(({ document }) => {
  const cells = [...document.querySelectorAll<HTMLButtonElement>("main button[aria-pressed][aria-label][title]")];
  const rows = [...document.querySelectorAll('main div[data-sel] > [role=checkbox]')];
  const count = document.querySelector("[data-selection-bar] b");
  return {
    countMatches: !count || !cells.some(b => b.hasAttribute("data-sel")) || Number(count.textContent) === document.querySelectorAll('main button[data-sel][aria-pressed=true]').length,
    unavailable: cells.filter(b => b.ariaLabel?.includes(": not aired")).every(b =>
      b.disabled && !b.hasAttribute("data-sel") && b.ariaPressed === "false"),
    consistent: rows.every(row => {
      const id = row.parentElement!.getAttribute("data-sel");
      return cells.some(b => b.dataset.sel === id && b.ariaPressed === row.ariaChecked);
    }),
  };
});
export const unairedCannotBeSelected = always(() => episodes.current.unavailable);
export const episodeCountMatchesStrip = always(() => episodes.current.countMatches);
export const episodeRowsMatchStrip = always(() => episodes.current.consistent);

const controls = extract(({ document }) => {
  const buttons = [...document.querySelectorAll("button")];
  return {
    empty: buttons.filter(b => /^Select (episodes|movies|releases)$/.test(b.firstElementChild?.textContent?.trim() ?? "")).every(b => b.disabled),
    cancel: [...document.querySelectorAll('[role=alertdialog][data-state=open]')].every(dialog =>
      dialog.querySelector('[data-slot=alert-dialog-cancel]:not(:disabled)') !== null),
    locked: [...document.querySelectorAll("main b")].filter(b => b.textContent === "Prowlarr").every(b =>
      b.parentElement?.textContent?.includes("env") && !b.parentElement.querySelector("button")),
    progress: [...document.querySelectorAll("[role=progressbar]")].every(bar => {
      const n = Number(bar.ariaValueNow);
      return bar.ariaValueNow !== null && n >= 0 && n <= 100;
    }),
    batches: [...document.querySelectorAll('[role=dialog] span')].every(span => {
      const match = span.textContent?.match(/^(\d+)\/(\d+) indexers$/);
      return !match || Number(match[1]) <= Number(match[2]);
    }),
  };
});
export const confirmationCanBeCancelled = always(() => controls.current.cancel);
export const configuredProwlarrLocked = always(() => controls.current.locked);
export const emptyGetDisabled = always(() => controls.current.empty);
export const downloadProgressInRange = always(() => controls.current.progress);
export const indexersCannotOvercount = always(() => controls.current.batches);

const quickLookFits = extract(({ document, window }) => {
  const dialog = document.querySelector('[data-slot=dialog-content][data-state=open]:has(dl)');
  if (!dialog) return true;
  const { top, bottom } = dialog.getBoundingClientRect();
  return top >= 0 && bottom <= window.innerHeight && dialog.scrollWidth <= dialog.clientWidth &&
    (dialog.scrollHeight <= dialog.clientHeight || window.getComputedStyle(dialog).overflowY === "auto");
});
export const quickLookActionsReachable = always(() => quickLookFits.current);

const adminTabs = extract(({ document, window }) => {
  if (document.querySelector("main h1")?.textContent !== "Admin") return true;
  const tabs = document.querySelector("main [role=tablist]");
  if (!tabs) return true;
  const wide = window.matchMedia("(min-width: 48rem)").matches;
  const style = window.getComputedStyle(tabs);
  return wide ? tabs.ariaOrientation === "vertical" && style.flexDirection === "column"
    : tabs.ariaOrientation === "horizontal" && style.flexDirection === "row" && style.flexWrap === "wrap";
});
export const adminTabsFollowLayout = always(eventually(() => adminTabs.current).within(1, "seconds"));

const waiting = extract(({ document }) =>
  [...document.querySelectorAll('[role=dialog][data-state=open] span')].some(span =>
    /^(\d+)\/(\d+|…) indexers$/.test(span.textContent ?? "") && span.previousElementSibling?.classList.contains("animate-spin"))
);
export const searchFinishesOrCloses = always(eventually(() => !waiting.current).within(6, "seconds"));
