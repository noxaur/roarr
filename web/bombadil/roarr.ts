import { always, eventually } from "@antithesishq/bombadil";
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
  ...[70, 71, 73, 74, 80, 86, 88].map(code => ({ PressKey: { code } })),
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
  [4, actions(() => [{ TypeText: { text: { Regexp: "Dune|Andor|Severance|2023|Radiohead|missing" } } }]).when(editing)],
]);

export const explore = weighted([
  [1, interactions.when(mounted)],
  [1, actions(() => ["Wait"]).when(() => !mounted.current)],
]);

const shelf = extract(({ document }) => {
  const heading = document.querySelector("main h1")?.textContent ?? "";
  const kinds: Record<string, string> = { Shows: "tv", Movies: "movie", Music: "music", Audiobooks: "audiobook" };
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
    empty: buttons.filter(b => /^Select (episodes|albums|books|movies|releases)$/.test(b.firstElementChild?.textContent?.trim() ?? "")).every(b => b.disabled),
    cancel: [...document.querySelectorAll('[role=alertdialog][data-state=open]')].every(dialog =>
      dialog.querySelector('[data-slot=alert-dialog-cancel]:not(:disabled)') !== null),
    locked: [...document.querySelectorAll("main b")].filter(b => b.textContent === "Prowlarr").every(b =>
      b.parentElement?.textContent?.includes("env") && !b.parentElement.querySelector("button")),
    progress: [...document.querySelectorAll("[role=progressbar]")].every(bar => {
      const n = Number(bar.ariaValueNow);
      return bar.ariaValueNow !== null && n >= 0 && n <= 100;
    }),
    exclusive: [...document.querySelectorAll("[role=radiogroup]")].every(group =>
      group.querySelectorAll('[role=radio][aria-checked=true]').length <= 1),
    search: [...document.querySelectorAll("[cmdk-list]")].every(list =>
      list.querySelectorAll('[cmdk-item][aria-selected=true]').length <= 1),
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
export const radioChoicesExclusive = always(() => controls.current.exclusive);
export const singlePaletteHighlight = always(() => controls.current.search);
export const indexersCannotOvercount = always(() => controls.current.batches);

const waiting = extract(({ document }) =>
  [...document.querySelectorAll('[role=dialog][data-state=open] span')].some(span =>
    /^(\d+)\/(\d+|…) indexers$/.test(span.textContent ?? "") && span.previousElementSibling?.classList.contains("animate-spin"))
);
export const searchFinishesOrCloses = always(eventually(() => !waiting.current).within(6, "seconds"));

const works = extract(({ document, window }) => {
  const kind = window.location.pathname.split("/")[1];
  if (kind !== "music" && kind !== "audiobook") return null;
  const pick = [...document.querySelectorAll("main button")].find(b =>
    b.checkVisibility() && /^Pick releases? manually$/.test(b.textContent?.trim() ?? ""));
  if (!pick) return null;
  const selected = [...document.querySelectorAll('main label [role=checkbox][aria-checked=true]')];
  return {
    selected: selected.map(b => b.ariaLabel),
    unit: kind === "music" ? "albums" : "books",
    get: pick.previousElementSibling?.firstElementChild?.textContent?.trim() ?? "",
    pickDisabled: pick.hasAttribute("disabled"),
  };
});
export const creatorActionsMatchSelection = always(() => {
  const page = works.current;
  if (!page) return true;
  const { selected, unit, get, pickDisabled } = page;
  if (!selected.length) return pickDisabled && get === `Select ${unit}`;
  const target = selected.length === 1 ? selected[0] : `${selected.length} ${unit}`;
  return !pickDisabled && (get === `Get ${target}` || get === `Got ${target}`);
});
