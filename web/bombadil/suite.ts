import { eventually } from "@antithesishq/bombadil";
import { actions, extract } from "@antithesishq/bombadil/browser";
import { clicks } from "@antithesishq/bombadil/browser/defaults/actions";
import { explore as random } from "./roarr.ts";
export * from "./roarr.ts";

// A mounted shell alone doesn't establish that the fixture reached the UI.
const ready = extract(({ document, window }) => {
  const heading = document.querySelector("main h1")?.textContent;
  const checked = [...document.querySelectorAll('main label [role=checkbox][aria-checked=true]')];
  const dialog = document.querySelector('[role=dialog][data-state=open]');
  switch (window.location.pathname) {
    case "/":
      return heading === "Library" && ["tv:1", "movie:12", "music:4294967301", "audiobook:4294967400"]
        .every(key => document.querySelector(`main a[data-sel="${key}"]`));
    case "/tv/1":
      return heading === "Severance" && [...document.querySelectorAll("main button")].some(b =>
        b.textContent?.startsWith("Got S02E08"));
    case "/movie/12":
      return heading === "The French Dispatch" && dialog?.textContent?.includes("4/4 indexers") === true &&
        !!dialog.querySelector('[role=checkbox][aria-label^="Select "]');
    case "/admin":
      return heading === "Admin" && [...document.querySelectorAll("main b")].some(b => b.textContent === "Prowlarr");
    case "/downloads":
      return heading === "Downloads" && !!document.querySelector('main [role=progressbar][aria-label=Severance][aria-valuenow="62"]');
    case "/music/4294967301":
      return heading === "Radiohead" && checked.length === 1 && checked[0].ariaLabel === "Kid A";
    case "/audiobook/4294967400":
      return heading === "Brandon Sanderson" && checked.length === 1 && checked[0].ariaLabel === "The Well of Ascension";
    case "/tv/3":
      return heading === "Sousou no Frieren" && dialog?.textContent?.includes("mock indexer failure") === true &&
        dialog.textContent.includes("1/4 indexers");
    default:
      return false;
  }
});
export const startingPageLoaded = eventually(() => ready.current).within(5, "seconds");

// Severance has exactly one aired, missing episode that isn't already queued.
const canGet = extract(({ document, window }) => {
  if (window.location.pathname !== "/tv/1") return false;
  const selected = document.querySelectorAll('main button[data-sel][aria-pressed=true]');
  return document.querySelectorAll("main button[data-sel]").length === 18 &&
    document.querySelectorAll('main button[aria-label*=": not aired"]:disabled').length === 2 &&
    selected.length === 1 && selected[0].ariaLabel?.startsWith("S02E08 ") === true;
});
const getEpisode = clicks.filter(a => typeof a === "object" && "Click" in a &&
  a.Click.fingerprint.textContent?.startsWith("Get S02E08") === true);

let requested = false;
let started = false;
export const explore = actions(() => {
  if (!started && !ready.current) {
    if (canGet.current && !requested) {
      requested = true;
      return getEpisode.generate();
    }
    return ["Wait"];
  }
  started = true;
  return random.generate();
});
