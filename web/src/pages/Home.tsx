import { memo, useCallback, useDeferredValue, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type MouseEvent, type ReactNode } from "react";
import { Check, ChevronDown, Copy, Download, ExternalLink, Eye, FolderSync, LayoutGrid, List, ListChecks, Pin, Radar, Search, Trash2, X } from "lucide-react";
import { toast } from "sonner";
import { api, type LibraryItem } from "@/lib/api";
import { autoGet, run, withPick } from "@/lib/actions";
import { copyText } from "@/lib/copy";
import { bytes, plural, fold } from "@/lib/format";
import { foldedTitles, libraryHref } from "@/lib/rank";
import { Link, useRouter } from "@/lib/router";
import { usePointerSelect } from "@/lib/select";
import { ARR_KEEPERS, appNames, titleKeepers } from "@/lib/keeper";
import { keyIsBusy, LIBRARY_FILTERS as FILTERS, useShell } from "@/lib/shell";
import { useStore } from "@/lib/store";
import { done } from "@/lib/undo";
import { cn } from "@/lib/utils";
import { Button } from "@/components/ui/button";
import {
  ContextMenu,
  ContextMenuContent,
  ContextMenuItem,
  ContextMenuLabel,
  ContextMenuRadioGroup,
  ContextMenuRadioItem,
  ContextMenuSeparator,
  ContextMenuShortcut,
  ContextMenuSub,
  ContextMenuSubContent,
  ContextMenuSubTrigger,
  ContextMenuTrigger,
} from "@/components/ui/context-menu";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";
import { DropdownMenu, DropdownMenuContent, DropdownMenuRadioGroup, DropdownMenuRadioItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { Segmented } from "@/components/ui/segmented";
import { Skeleton } from "@/components/ui/skeleton";
import { useConfirm } from "@/components/Confirm";
import { Bar, CellStrip, Dot, Empty, Kbd, Notice, SameWidth, libraryCells, type Tone } from "@/components/kit";
import { removeTitlePrompt, SelectionBar } from "@/components/Manage";
import { PosterImg } from "@/components/Poster";

type Filter = (typeof FILTERS)[number][0];
type Kind = LibraryItem["kind"];
type Sort = "title" | "year" | "missing" | "size";
type View = "grid" | "list";
type Size = "s" | "m" | "l";

const SORTS: [Sort, string][] = [
  ["title", "Title A–Z"],
  ["year", "Newest first"],
  ["missing", "Most missing"],
  ["size", "Largest on disk"],
];
const MIN: Record<Size, number> = { s: 124, m: 164, l: 224 };

const missingOf = (it: LibraryItem) => Math.max(0, it.total - it.have);

export function missingRequest(it: LibraryItem, downloading: boolean): Parameters<typeof api.auto>[0] | undefined {
  if (!missingOf(it)) return;
  if (it.kind === "tv") return { kind: "tv", seriesId: it.id, missingOnly: true };
  if (!downloading && it.tmdbId) return { kind: "movie", movies: [it.tmdbId] };
}

/** A setting remembered in this browser. */
function useStored<T extends string>(key: string, initial: T, allowed: readonly string[]): [T, (v: T) => void] {
  const [v, setV] = useState<T>(() => {
    try {
      const s = localStorage.getItem(key);
      return s && allowed.includes(s) ? (s as T) : initial;
    } catch {
      return initial;
    }
  });
  const set = useCallback(
    (x: T) => {
      try {
        localStorage.setItem(key, x);
      } catch {
        /* private mode */
      }
      setV(x);
    },
    [key],
  );
  return [v, set];
}

export function Home({ kind }: { kind?: Kind }) {
  const { library, pinned, setPinned, libraryLoaded: complete, libraryErrors, reloadLibrary, patchLibrary, reloadActivity, activityFeed, appStatus } = useStore();
  const activeHrefs = useSyncExternalStore(activityFeed.subscribe, activityFeed.activeHrefs, activityFeed.activeHrefs);
  const keepers = appStatus?.library ?? ARR_KEEPERS;
  const appsOf = (xs: LibraryItem[]) => appNames(titleKeepers(xs, keepers), xs.map((i) => i.kind));
  const { navigate, search } = useRouter();
  const { openSearch, toggleDownloads, openShortcuts } = useShell();
  const confirm = useConfirm();

  const [filter, setFilter] = useStored<Filter>("roarr.filter", "all", FILTERS.map((f) => f[0]));
  const [sort, setSort] = useStored<Sort>("roarr.sort", "title", SORTS.map((s) => s[0]));
  const [view, setView] = useStored<View>("roarr.view", "grid", ["grid", "list"]);
  const [size, setSize] = useStored<Size>("roarr.size", "m", ["s", "m", "l"]);
  const [find, setFind] = useState("");
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [cursor, setCursor] = useState<string | null>(null);
  const [peekKey, setPeekKey] = useState<string | null>(null);
  const [menuFor, setMenuFor] = useState<string | null>(null);
  const anchor = useRef<string | null>(null);
  const findRef = useRef<HTMLInputElement>(null);
  const shelf = useRef<HTMLDivElement>(null);

  // "/?filter=missing" from the command palette.
  useEffect(() => {
    const f = search.get("filter");
    if (f && FILTERS.some(([k]) => k === f)) {
      setFilter(f as Filter);
      navigate("/", { replace: true });
    }
  }, [search, setFilter, navigate]);

  const isDownloading = useCallback((it: LibraryItem) => activeHrefs.has(libraryHref(it)), [activeHrefs]);

  const counts = useMemo(() => {
    const c: Record<Filter, number> = { all: 0, missing: 0, downloading: 0, unmonitored: 0, pinned: 0 };
    for (const it of library) {
      if (kind && it.kind !== kind) continue;
      c.all++;
      if (missingOf(it) > 0) c.missing++;
      if (isDownloading(it)) c.downloading++;
      if (!it.monitored) c.unmonitored++;
      if (pinned.has(it.key)) c.pinned++;
    }
    return c;
  }, [library, isDownloading, pinned, kind]);

  // Typing stays instant; the shelf filters a frame behind on big libraries.
  const findLater = useDeferredValue(find);
  const items = useMemo(() => {
    const q = fold(findLater);
    const keep = (it: LibraryItem) => {
      if (kind && it.kind !== kind) return false;
      if (q && !foldedTitles(it).some((t) => t.includes(q)) && !String(it.year ?? "").includes(q)) return false;
      switch (filter) {
        case "missing":
          return missingOf(it) > 0;
        case "downloading":
          return isDownloading(it);
        case "unmonitored":
          return !it.monitored;
        case "pinned":
          return pinned.has(it.key);
        default:
          return true;
      }
    };
    const by: Record<Sort, (a: LibraryItem, b: LibraryItem) => number> = {
      title: () => 0,
      year: (a, b) => (b.year ?? 0) - (a.year ?? 0),
      missing: (a, b) => missingOf(b) - missingOf(a),
      size: (a, b) => (b.sizeOnDisk ?? 0) - (a.sizeOnDisk ?? 0),
    };
    const matches = library.filter(keep).sort((a, b) => Number(pinned.has(b.key)) - Number(pinned.has(a.key)) || by[sort](a, b));
    // Keep every received title searchable without rebuilding thousands of cards per preview.
    return complete ? matches : matches.slice(0, 320);
  }, [library, complete, findLater, filter, sort, pinned, isDownloading, kind]);
  const libraryLoaded = complete || items.length > 0;

  const byKey = useMemo(() => new Map(library.map((i) => [i.key, i])), [library]);
  const peek = peekKey ? byKey.get(peekKey) ?? null : null;
  // Selection survives filtering but never points at titles that are gone.
  useEffect(() => {
    setPeekKey((key) => (key && byKey.has(key) ? key : null));
    setSelected((s) => {
      const n = new Set([...s].filter((k) => byKey.has(k)));
      return n.size === s.size ? s : n;
    });
  }, [byKey]);

  const { box, onMouseDown, swallowClick } = usePointerSelect({
    selected,
    onChange: setSelected,
    orderedItems: (root) => root.getElementsByTagName("a"),
  });

  // What an action applies to: the selection when the target is part of it,
  // otherwise just the target.
  const targetsOf = useCallback(
    (key?: string | null): LibraryItem[] => {
      const keys = key ? (selected.has(key) && selected.size > 1 ? [...selected] : [key]) : [...selected];
      return keys.map((k) => byKey.get(k)).filter((x): x is LibraryItem => !!x);
    },
    [selected, byKey],
  );

  // ---------- actions ----------
  const canGet = (it: LibraryItem) => !!missingRequest(it, isDownloading(it));
  const getLabel = (it: LibraryItem) => {
    if (it.kind === "movie") return "Get it";
    return isDownloading(it) ? "Get missing" : `Get ${plural(missingOf(it), "missing episode")}`;
  };
  const getMissing = async (xs: LibraryItem[]) => {
    let requested = false;
    for (const it of xs) {
      const body = missingRequest(it, isDownloading(it));
      if (!body) continue;
      requested = true;
      await autoGet(body, it.kind === "tv" ? `the missing episodes of ${it.title}` : it.title);
    }
    if (!requested) return toast("Nothing missing there");
    reloadActivity();
    setTimeout(() => reloadLibrary(), 1500);
  };

  // The shelf changes at once; titles the server refuses flip back.
  const setMonitored = async (xs: LibraryItem[], on: boolean, quiet = false) => {
    patchLibrary(xs.map((it) => it.key), { monitored: on });
    const ok = await Promise.all(xs.map((it) => api.patchTitle(it, { monitored: on }).then(() => true, () => false)));
    const failed = xs.filter((_, i) => !ok[i]);
    if (failed.length) {
      patchLibrary(failed.map((it) => it.key), { monitored: !on });
      toast.error(`${failed.length} of ${xs.length} could not be changed`);
    }
    if (!quiet && failed.length < xs.length) {
      const changed = xs.filter((_, i) => ok[i]);
      const what = changed.length === 1 ? changed[0].title : plural(changed.length, "title");
      done(on ? `Monitoring ${what}` : `Stopped monitoring ${what}`, () => setMonitored(changed, !on, true));
    }
    reloadLibrary(true);
    return failed.length === 0;
  };
  const toggleMonitor = (xs: LibraryItem[]) => {
    if (!xs.length) return;
    const on = !xs.every((i) => i.monitored);
    setMonitored(xs.filter((i) => i.monitored !== on), on);
  };

  const togglePin = (xs: LibraryItem[]) => {
    if (!xs.length) return;
    const unpin = xs.every((i) => pinned.has(i.key));
    const changed = xs.filter((i) => pinned.has(i.key) === unpin);
    const apply = (remove: boolean) => setPinned((current) => {
      const next = new Set(current);
      for (const { key } of changed) remove ? next.delete(key) : next.add(key);
      return next;
    });
    apply(unpin);
    const what = changed.length === 1 ? changed[0].title : plural(changed.length, "title");
    done(`${unpin ? "Unpinned" : "Pinned"} ${what}`, () => apply(!unpin));
  };

  const command = (xs: LibraryItem[], name: "search" | "refresh") => {
    if (!xs.length) return;
    run(
      name === "search" ? `Asking ${appsOf(xs)} to search…` : "Asking for a rescan…",
      () => Promise.all(xs.map((it) => api.titleCommand(it, name))),
      name === "search" ? `Search started for ${xs.length === 1 ? xs[0].title : plural(xs.length, "title")}` : "Rescan started",
    ).then((ok) => ok && name === "refresh" && setTimeout(() => reloadLibrary(true), 2500));
  };

  const remove = async (xs: LibraryItem[]) => {
    if (!xs.length) return;
    const one = xs.length === 1 ? xs[0] : null;
    const owners = titleKeepers(xs, keepers);
    const native = xs.some((it) => owners[it.kind] === "roarr");
    const a = await confirm(removeTitlePrompt(appsOf(xs), one ? one.title : xs.length, native));
    if (!a) return;
    const ok = await run(
      `Removing ${one ? one.title : plural(xs.length, "title")}…`,
      () => Promise.all(xs.map((it) => api.removeTitle(it, a.checked.files, owners[it.kind] === "roarr" && a.checked.torrent))),
      a.checked.files ? "Removed, files deleted" : "Removed from the library",
    );
    if (ok) {
      setSelected(new Set());
      reloadLibrary(true);
    }
  };

  const copyTitle = (it: LibraryItem) => copyText(it.title, `Copied “${it.title}”`);

  const toggle = (key: string, range = false) => {
    const n = new Set(selected);
    let keys = [key];
    if (range && anchor.current) {
      const order = items.map((i) => i.key);
      const a = order.indexOf(anchor.current);
      const b = order.indexOf(key);
      if (a >= 0 && b >= 0) keys = order.slice(Math.min(a, b), Math.max(a, b) + 1);
    }
    const on = range ? true : !n.has(key);
    keys.forEach((k) => (on ? n.add(k) : n.delete(k)));
    anchor.current = key;
    setCursor(key);
    setSelected(n);
  };
  const selectAll = complete ? () => setSelected(new Set(items.map((i) => i.key))) : undefined;
  const invert = complete ? () => setSelected(new Set(items.filter((i) => !selected.has(i.key)).map((i) => i.key))) : undefined;

  // ---------- keyboard and clicks ----------
  const focusKey = (key: string) => {
    setCursor(key);
    shelf.current?.querySelector<HTMLElement>(`[data-sel="${CSS.escape(key)}"]`)?.focus({ preventScroll: false });
  };
  const keepInView = useRef<HTMLElement | null>(null);
  useLayoutEffect(() => {
    keepInView.current?.scrollIntoView({ block: "nearest" });
    keepInView.current = null;
  });

  const columns = () => {
    if (view === "list") return 1;
    const els = shelf.current?.querySelectorAll<HTMLElement>("[data-sel]");
    if (!els || els.length < 2) return 1;
    const top = els[0].getBoundingClientRect().top;
    let n = 0;
    for (const el of els) {
      if (Math.abs(el.getBoundingClientRect().top - top) > 4) break;
      n++;
    }
    return Math.max(1, n);
  };

  // Stable row handlers and keyboard shortcuts need the order and selection on screen.
  const state = { items, cursor, selected, getMissing, toggleMonitor, togglePin, remove, copyTitle, toggle, selectAll, invert, focusKey, columns, targetsOf };
  const latest = useRef(state);
  useLayoutEffect(() => {
    latest.current = state;
  });

  const onItemClick = useCallback((e: MouseEvent, key: string) => {
    if (swallowClick()) return e.preventDefault();
    const { selected, toggle } = latest.current;
    const tick = (e.target as HTMLElement).closest("[data-tick]");
    if (e.shiftKey || e.metaKey || e.ctrlKey || tick || selected.size > 0) {
      e.preventDefault();
      return toggle(key, e.shiftKey);
    }
    setCursor(key);
  }, [swallowClick]);

  useEffect(() => {
    const on = (e: KeyboardEvent) => {
      const A = latest.current;
      const { items, cursor, selected } = A;
      if (e.key === "Escape" && !e.defaultPrevented && !document.querySelector("[role=dialog],[role=alertdialog],[role=menu]")) {
        if (document.activeElement === findRef.current) {
          setFind("");
          findRef.current?.blur();
        } else if (selected.size) setSelected(new Set());
        return;
      }
      // A key a focused control already used (arrows in a segmented control) is not a library shortcut.
      if (keyIsBusy(e) || e.altKey || e.defaultPrevented) return;
      if (e.key === " " && e.target instanceof HTMLElement && e.target.closest("button, a:not([data-sel])")) return;
      const mod = e.metaKey || e.ctrlKey;
      const k = e.key.length === 1 ? e.key.toLowerCase() : e.key;
      const i = items.findIndex((x) => x.key === cursor);
      const cur = i >= 0 ? items[i] : undefined;
      if (mod) {
        if (k === "a") {
          e.preventDefault();
          A.selectAll?.();
        } else if (k === "c" && cur && !getSelection()?.toString()) {
          e.preventDefault();
          A.copyTitle(cur);
        }
        return;
      }
      const move = (d: number) => {
        const n = items[Math.max(0, Math.min(items.length - 1, i < 0 ? 0 : i + d))];
        if (n) A.focusKey(n.key);
      };
      const targets = () => A.targetsOf(cur?.key ?? null);
      const map: Record<string, () => void> = {
        ArrowRight: () => move(1),
        l: () => move(1),
        ArrowLeft: () => move(-1),
        h: () => move(-1),
        ArrowDown: () => move(A.columns()),
        j: () => move(A.columns()),
        ArrowUp: () => move(-A.columns()),
        k: () => move(-A.columns()),
        x: () => cur && A.toggle(cur.key),
        " ": () => cur && setPeekKey(cur.key),
        g: () => A.getMissing(targets()),
        m: () => A.toggleMonitor(targets()),
        p: () => A.togglePin(targets()),
        i: () => A.invert?.(),
        f: () => findRef.current?.focus(),
        v: () => setView(view === "grid" ? "list" : "grid"),
        "-": () => setSize(size === "l" ? "m" : "s"),
        "=": () => setSize(size === "s" ? "m" : "l"),
        "+": () => setSize(size === "s" ? "m" : "l"),
        Backspace: () => A.remove(targets()),
        Delete: () => A.remove(targets()),
      };
      FILTERS.forEach(([f], n) => (map[String(n + 1)] = () => setFilter(f)));
      const fn = map[k];
      if (fn) {
        e.preventDefault();
        const link = e.target;
        if (["v", "-", "=", "+"].includes(k) && link instanceof HTMLElement && link.dataset.sel) {
          const rect = link.getBoundingClientRect();
          if (rect.bottom > 0 && rect.top < innerHeight) keepInView.current = link;
        }
        fn();
      }
    };
    addEventListener("keydown", on);
    return () => removeEventListener("keydown", on);
  }, [view, size, setView, setSize, setFilter]);

  // ---------- context menu ----------
  const menuTargets = menuFor ? targetsOf(menuFor) : [];
  const menuOne = menuTargets.length === 1 ? menuTargets[0] : null;
  const onMenuCapture = (e: MouseEvent) => {
    const el = (e.target as HTMLElement).closest<HTMLElement>("[data-sel]");
    setMenuFor(el?.dataset.sel ?? null);
    if (el?.dataset.sel) setCursor(el.dataset.sel);
  };

  const titleMenu = (
    <>
      <ContextMenuLabel className="truncate text-xs font-normal text-muted-foreground">
        {menuOne ? [menuOne.title, menuOne.year].filter(Boolean).join(" ") : `${menuTargets.length} selected`}
      </ContextMenuLabel>
      {menuOne && (
        <>
          <ContextMenuItem onSelect={() => navigate(libraryHref(menuOne))}>
            <ExternalLink /> Open <ContextMenuShortcut>↵</ContextMenuShortcut>
          </ContextMenuItem>
          <ContextMenuItem onSelect={() => setPeekKey(menuOne.key)}>
            <Eye /> Quick look <ContextMenuShortcut>Space</ContextMenuShortcut>
          </ContextMenuItem>
          <ContextMenuItem onSelect={() => open(libraryHref(menuOne), "_blank")}>
            <ExternalLink /> Open in new tab
          </ContextMenuItem>
        </>
      )}
      <ContextMenuSeparator />
      {menuTargets.some(canGet) && (
        <ContextMenuItem onSelect={() => getMissing(menuTargets)}>
          <Download /> {menuOne ? getLabel(menuOne) : "Get everything missing"}
          <ContextMenuShortcut>G</ContextMenuShortcut>
        </ContextMenuItem>
      )}
      {menuOne && (
        <ContextMenuItem onSelect={() => navigate(withPick(libraryHref(menuOne)))}>
          <ListChecks /> {menuOne.have > 0 && missingOf(menuOne) === 0 ? "Pick a replacement manually…" : menuOne.kind === "movie" ? "Pick release manually…" : "Pick releases manually…"}
        </ContextMenuItem>
      )}
      <ContextMenuItem onSelect={() => command(menuTargets, "search")}>
        <Radar /> {appsOf(menuTargets)} search
      </ContextMenuItem>
      <ContextMenuItem onSelect={() => command(menuTargets, "refresh")}>
        <FolderSync /> Rescan disk
      </ContextMenuItem>
      <ContextMenuSeparator />
      <ContextMenuItem onSelect={() => toggleMonitor(menuTargets)}>
        <Eye /> {menuTargets.every((i) => i.monitored) ? "Stop monitoring" : "Monitor"} <ContextMenuShortcut>M</ContextMenuShortcut>
      </ContextMenuItem>
      <ContextMenuItem onSelect={() => togglePin(menuTargets)}>
        <Pin /> {menuTargets.every((i) => pinned.has(i.key)) ? "Unpin" : "Pin to top"} <ContextMenuShortcut>P</ContextMenuShortcut>
      </ContextMenuItem>
      <ContextMenuItem onSelect={() => (menuTargets.length > 1 ? setSelected(new Set()) : menuOne && toggle(menuOne.key))}>
        <Check /> {menuTargets.length > 1 ? "Deselect all" : menuOne && selected.has(menuOne.key) ? "Deselect" : "Select"} <ContextMenuShortcut>X</ContextMenuShortcut>
      </ContextMenuItem>
      {menuOne && (
        <ContextMenuItem onSelect={() => copyTitle(menuOne)}>
          <Copy /> Copy title <ContextMenuShortcut>⌘C</ContextMenuShortcut>
        </ContextMenuItem>
      )}
      <ContextMenuSeparator />
      <ContextMenuItem variant="destructive" onSelect={() => remove(menuTargets)}>
        <Trash2 /> {menuOne ? `Remove from ${appsOf(menuTargets)}` : `Remove ${menuTargets.length}`} <ContextMenuShortcut>⌫</ContextMenuShortcut>
      </ContextMenuItem>
    </>
  );

  const libraryMenu = (
    <>
      <ContextMenuLabel className="text-xs font-normal text-muted-foreground">Library</ContextMenuLabel>
      <ContextMenuItem onSelect={openSearch}>
        <Search /> Find a title <ContextMenuShortcut>⌘K</ContextMenuShortcut>
      </ContextMenuItem>
      <ContextMenuItem onSelect={() => run(`Refreshing from ${appNames(keepers)}…`, () => reloadLibrary(true, { throwOnError: true }), "Refresh complete")}>
        <FolderSync /> Refresh library
      </ContextMenuItem>
      <ContextMenuSeparator />
      <ContextMenuSub>
        <ContextMenuSubTrigger>View as</ContextMenuSubTrigger>
        <ContextMenuSubContent>
          <ContextMenuRadioGroup value={view} onValueChange={(v) => setView(v as View)}>
            <ContextMenuRadioItem value="grid">Grid</ContextMenuRadioItem>
            <ContextMenuRadioItem value="list">List</ContextMenuRadioItem>
          </ContextMenuRadioGroup>
        </ContextMenuSubContent>
      </ContextMenuSub>
      <ContextMenuSub>
        <ContextMenuSubTrigger>Sort by</ContextMenuSubTrigger>
        <ContextMenuSubContent>
          <ContextMenuRadioGroup value={sort} onValueChange={(v) => setSort(v as Sort)}>
            {SORTS.map(([k, l]) => (
              <ContextMenuRadioItem key={k} value={k}>
                {l}
              </ContextMenuRadioItem>
            ))}
          </ContextMenuRadioGroup>
        </ContextMenuSubContent>
      </ContextMenuSub>
      <ContextMenuSub>
        <ContextMenuSubTrigger>Show</ContextMenuSubTrigger>
        <ContextMenuSubContent>
          <ContextMenuRadioGroup value={filter} onValueChange={(v) => setFilter(v as Filter)}>
            {FILTERS.map(([k, l], n) => (
              <ContextMenuRadioItem key={k} value={k}>
                {l} <ContextMenuShortcut>{n + 1}</ContextMenuShortcut>
              </ContextMenuRadioItem>
            ))}
          </ContextMenuRadioGroup>
        </ContextMenuSubContent>
      </ContextMenuSub>
      <ContextMenuSub>
        <ContextMenuSubTrigger>Poster size</ContextMenuSubTrigger>
        <ContextMenuSubContent>
          <ContextMenuRadioGroup value={size} onValueChange={(v) => setSize(v as Size)}>
            <ContextMenuRadioItem value="s">Small</ContextMenuRadioItem>
            <ContextMenuRadioItem value="m">Medium</ContextMenuRadioItem>
            <ContextMenuRadioItem value="l">Large</ContextMenuRadioItem>
          </ContextMenuRadioGroup>
        </ContextMenuSubContent>
      </ContextMenuSub>
      <ContextMenuSeparator />
      <ContextMenuItem disabled={!selectAll} onSelect={selectAll}>
        <Check /> Select all <ContextMenuShortcut>⌘A</ContextMenuShortcut>
      </ContextMenuItem>
      <ContextMenuItem onSelect={toggleDownloads}>
        <Download /> Downloads panel <ContextMenuShortcut>D</ContextMenuShortcut>
      </ContextMenuItem>
      <ContextMenuItem onSelect={openShortcuts}>
        Keyboard shortcuts <ContextMenuShortcut>?</ContextMenuShortcut>
      </ContextMenuItem>
    </>
  );

  // ---------- render ----------
  const titles = items.map((it, index) => (
    <ShelfItem
      key={it.key}
      it={it}
      view={view}
      eager={index < 32}
      active={cursor === it.key}
      selected={selected.has(it.key)}
      pinned={pinned.has(it.key)}
      downloading={isDownloading(it)}
      onClick={onItemClick}
      onFocus={setCursor}
    />
  ));
  const selItems = targetsOf(null);

  return (
    <div className="flex flex-col gap-6">
      <header className="flex flex-wrap items-center justify-between gap-x-8 gap-y-4">
        <h1 className="text-[24px] leading-8 font-semibold">{kind === "tv" ? "Shows" : kind === "movie" ? "Movies" : "Library"}</h1>
        <div className="flex flex-wrap items-center gap-2">
          <label className="relative flex items-center">
            <Search className="pointer-events-none absolute left-3 size-4 text-muted-foreground" />
            <span className="sr-only">Filter the library</span>
            <input
              ref={findRef}
              value={find}
              onChange={(e) => setFind(e.target.value)}
              onKeyDown={(e) => e.key === "Enter" && e.currentTarget.blur()}
              placeholder="Filter"
              className="h-8 w-48 rounded-[2px] bg-card pr-8 pl-8 text-[13px] outline-none placeholder:text-muted-foreground focus-visible:ring-2 focus-visible:ring-ring/60"
            />
            {find ? (
              <button onClick={() => setFind("")} className="absolute right-2 cursor-pointer text-muted-foreground hover:text-foreground" aria-label="Clear filter">
                <X className="size-4" />
              </button>
            ) : (
              <Kbd className="pointer-events-none absolute right-2">F</Kbd>
            )}
          </label>
          <Button variant="outline" size="sm" className="h-8" disabled={!selected.size && !selectAll} onClick={() => (selected.size ? setSelected(new Set()) : selectAll?.())}>
            <SameWidth shown={selected.size ? "Clear" : "Select all"} other={selected.size ? "Select all" : "Clear"} />
          </Button>
          <Segmented
            label="Poster size"
            size="sm"
            className="h-8"
            value={size}
            onChange={setSize}
            options={[
              ["s", "S", "Small posters (−)"],
              ["m", "M", "Medium posters"],
              ["l", "L", "Large posters (=)"],
            ]}
            disabled={view === "list"}
          />
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button variant="outline" size="sm" className="h-8 font-normal">
                {SORTS.find((s) => s[0] === sort)?.[1]} <ChevronDown className="opacity-60" />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              <DropdownMenuRadioGroup value={sort} onValueChange={(v) => setSort(v as Sort)}>
                {SORTS.map(([k, l]) => (
                  <DropdownMenuRadioItem key={k} value={k}>
                    {l}
                  </DropdownMenuRadioItem>
                ))}
              </DropdownMenuRadioGroup>
            </DropdownMenuContent>
          </DropdownMenu>
          <Segmented
            label="View"
            size="sm"
            className="h-8"
            value={view}
            onChange={setView}
            options={[
              ["grid", <LayoutGrid key="g" className="size-4" />, "Grid (V)"],
              ["list", <List key="l" className="size-4" />, "List (V)"],
            ]}
          />
        </div>
      </header>

      {Object.entries(libraryErrors).map(([svc, err]) => (
        <Notice key={svc}>
          <b className="capitalize">{svc}</b>: {err}
        </Notice>
      ))}

      <div className="flex flex-wrap gap-1">
        {FILTERS.map(([k, l], n) => (k === "all" || counts[k] > 0 || k === filter) && (
          <button
            key={k}
            onClick={() => setFilter(k)}
            title={`${l} (${n + 1})`}
            aria-pressed={filter === k}
            className={cn(
              "flex h-8 cursor-pointer items-center rounded-[2px] px-3 text-[13px] text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/60",
              filter === k && "bg-accent text-foreground",
            )}
          >
            {l}
          </button>
        ))}
        {!complete && library.length > 0 && (
          <span role="status" className="ml-2 flex min-h-8 items-center text-[13px] text-muted-foreground">
            Loading titles… {library.length.toLocaleString()}
          </span>
        )}
      </div>

      <ContextMenu onOpenChange={(o) => !o && setMenuFor(null)}>
        <ContextMenuTrigger asChild>
          <div ref={shelf} onMouseDown={onMouseDown} onContextMenuCapture={onMenuCapture} className="min-h-[50vh]">
            {!libraryLoaded ? (
              <Shelf min={MIN[size]}>
                {Array.from({ length: 12 }, (_, i) => (
                  <div key={i}>
                    <Skeleton className="aspect-[2/3]" />
                    <Skeleton className="mt-3 h-4 w-3/4" />
                  </div>
                ))}
              </Shelf>
            ) : items.length === 0 ? (
              <Empty>
                {libraryErrors.library ? (
                  "The library could not be loaded."
                ) : library.length === 0 ? (
                  <>
                    Nothing in {appNames(keepers).replace(" and ", " or ")} yet. <Kbd>⌘K</Kbd> finds a title.
                  </>
                ) : (
                  <>
                    Nothing matches.{" "}
                    <button
                      className="cursor-pointer font-medium text-foreground underline-offset-4 hover:underline"
                      onClick={() => {
                        setFilter("all");
                        setFind("");
                      }}
                    >
                      Show everything
                    </button>
                  </>
                )}
              </Empty>
            ) : (
              <Shelf min={view === "grid" ? MIN[size] : undefined} selecting={selected.size > 0}>
                {titles}
              </Shelf>
            )}
          </div>
        </ContextMenuTrigger>
        <ContextMenuContent className="w-64">{menuFor ? titleMenu : libraryMenu}</ContextMenuContent>
      </ContextMenu>

      {box && <div className="marquee" style={{ left: box.x, top: box.y, width: box.w, height: box.h }} />}

      <SelectionBar count={selected.size} onClear={() => setSelected(new Set())}>
        <BarBtn onClick={selectAll}>All</BarBtn>
        <BarBtn onClick={invert} hint="I">
          Invert
        </BarBtn>
        <span className="mx-1 h-5 w-px shrink-0 bg-border" />
        <Button size="sm" className="shrink-0" disabled={!selItems.some(canGet)} onClick={() => getMissing(selItems)}>
          <Download /> Get missing
        </Button>
        <BarBtn onClick={() => toggleMonitor(selItems)} hint="M">
          <SameWidth shown={selItems.every((i) => i.monitored) ? "Unmonitor" : "Monitor"} other={selItems.every((i) => i.monitored) ? "Monitor" : "Unmonitor"} />
        </BarBtn>
        <BarBtn onClick={() => command(selItems, "search")}>Search</BarBtn>
        <BarBtn onClick={() => togglePin(selItems)} hint="P">
          <SameWidth shown={selItems.every((i) => pinned.has(i.key)) ? "Unpin" : "Pin"} other={selItems.every((i) => pinned.has(i.key)) ? "Pin" : "Unpin"} />
        </BarBtn>
        <BarBtn onClick={() => remove(selItems)} hint="⌫" danger>
          Remove
        </BarBtn>
      </SelectionBar>

      <QuickLook
        item={peek}
        onClose={() => setPeekKey(null)}
        status={peek ? statusOf(peek, isDownloading(peek)) : undefined}
        getLabel={peek && canGet(peek) ? getLabel(peek) : undefined}
        onGet={(it) => {
          setPeekKey(null);
          getMissing([it]);
        }}
      />
    </div>
  );
}

function statusOf(it: LibraryItem, downloading: boolean): [string, Tone] {
  if (downloading) return ["Downloading", "live"];
  const miss = missingOf(it);
  if (miss > 0) return [it.kind === "movie" ? "Missing" : `${miss} missing`, it.monitored ? "miss" : "none"];
  return it.have > 0 ? ["On disk", "have"] : ["No files", "none"];
}

interface ShelfItemProps {
  it: LibraryItem;
  view: View;
  eager: boolean;
  active: boolean;
  selected: boolean;
  pinned: boolean;
  downloading: boolean;
  onClick: (e: MouseEvent, key: string) => void;
  onFocus: (key: string) => void;
}

// Keep native Find, link navigation and focus independent of the viewport.
// One observer updates just the titles entering or leaving the buffer.
const visibility = new WeakMap<Element, (near: boolean) => void>();
let observer: IntersectionObserver | undefined;

const ShelfItem = memo(function ShelfItem({ it, view, eager, active, selected, pinned, downloading, onClick, onFocus }: ShelfItemProps) {
  const [near, setNear] = useState(eager);
  const observe = useCallback((link: HTMLAnchorElement) => {
    const shared = observer ??= new IntersectionObserver((entries) => {
      for (const entry of entries) visibility.get(entry.target)?.(entry.isIntersecting);
    }, { rootMargin: "800px 0px" });
    visibility.set(link, setNear);
    shared.observe(link);
    return () => {
      shared.unobserve(link);
      visibility.delete(link);
    };
  }, []);
  const [label, dot] = statusOf(it, downloading);
  const type = it.kind === "tv" ? "Show" : "Movie";
  const size = view === "list" && it.sizeOnDisk ? bytes(it.sizeOnDisk) : undefined;
  const link = {
    ref: observe,
    to: libraryHref(it),
    "data-sel": it.key,
    "aria-label": [it.title, type, it.year, label, pinned && "Pinned", selected && "selected"].filter(Boolean).join(", "),
    "aria-description": size,
    draggable: false,
    onClick: (e: MouseEvent) => onClick(e, it.key),
    onFocus: () => onFocus(it.key),
  };
  // Find can scroll to a word past the ellipsis. Exposing the scroller
  // separately takes the browse cursor off the named link in Orca.
  const title = (
    <span
      title={it.title}
      aria-hidden
      tabIndex={-1}
      onScroll={({ currentTarget }) => { currentTarget.style.textOverflow = currentTarget.scrollLeft ? "clip" : ""; }}
      className={cn(
        "block overflow-x-auto text-ellipsis font-medium whitespace-nowrap [scrollbar-width:none]",
        view === "grid" ? "mt-2 text-[14px]" : "text-sm",
      )}
    >
      {it.title}
    </span>
  );
  if (view === "grid") {
    return (
      <Link
        {...link}
        className={cn("group -m-2 block min-w-0 rounded-[2px] p-2 outline-none focus-visible:ring-2 focus-visible:ring-ring/60", active && "bg-card")}
      >
        <div className={cn("relative aspect-[2/3] overflow-hidden rounded-[2px] bg-muted", selected && "ring-2 ring-white ring-offset-2 ring-offset-background")}>
          {near && <PosterImg src={it.poster} title={it.title} />}
          {/* Keep the hit target ready before the observer runs, but only animate nearby ticks. */}
          <span data-tick aria-hidden className="absolute top-2 right-2 size-5">
            {near && (
              <span
                className={cn(
                  "shelf-tick grid size-full place-items-center rounded-[2px] border-2 border-white/80 bg-black/40 text-transparent opacity-0 transition-opacity group-hover:opacity-100",
                  selected && "border-white bg-white text-black opacity-100",
                )}
              >
                {selected && <Check className="size-3" strokeWidth={3} />}
              </span>
            )}
          </span>
          {pinned && (
            <span className="absolute top-2 left-2 grid size-5 place-items-center rounded-[2px] bg-black/60 text-white" title="Pinned">
              <Pin className="size-3" fill="currentColor" />
            </span>
          )}
          {downloading && <DownloadProgress href={link.to} />}
        </div>
        {title}
        {near || it.total > 1 ? <PosterCells it={it} downloading={downloading} /> : <div className="mt-2 h-2" />}
      </Link>
    );
  }

  return (
    <Link
      {...link}
      className={cn(
        "grid h-12 grid-cols-[minmax(0,1fr)_112px] items-center gap-4 border-b px-3 outline-none hover:bg-card focus-visible:bg-accent sm:grid-cols-[minmax(0,1fr)_80px_60px_200px_100px_148px]",
        active && "bg-accent",
        selected && "bg-card",
      )}
    >
      <span className="flex min-w-0 items-center gap-3">
        <span
          data-tick
          aria-hidden
          className={cn("grid size-4 shrink-0 place-items-center rounded-[2px] border border-muted-foreground/70 text-transparent", selected && "border-white bg-white text-black")}
        >
          {near && selected && <Check className="size-3" strokeWidth={3} />}
        </span>
        <span className="h-8 w-5 shrink-0 overflow-hidden rounded-[2px] bg-muted">
          {near && <PosterImg src={it.poster} title={it.title} />}
        </span>
        {title}
        {pinned && <Pin className="size-3 shrink-0 text-muted-foreground" fill="currentColor" />}
      </span>
      {near && (
        <span aria-hidden className="contents">
          <span className="hidden text-[13px] text-muted-foreground sm:block">{type}</span>
          <span className="hidden font-mono text-xs text-muted-foreground sm:block">{it.year ?? ""}</span>
          <CellStrip cells={libraryCells(it, downloading, 16)} className="hidden sm:flex" />
          <span className="hidden font-mono text-xs text-muted-foreground tabular sm:block">{size ?? "—"}</span>
          <span className="flex items-center gap-2 text-[13px] text-muted-foreground">
            <Dot tone={dot} />
            <span className="truncate">{label}</span>
          </span>
        </span>
      )}
    </Link>
  );
});

function DownloadProgress({ href }: { href: string }) {
  const { activityFeed } = useStore();
  const read = () => activityFeed.progress(href);
  const progress = useSyncExternalStore(activityFeed.subscribe, read, read);
  if (progress === undefined) return null;
  return <Bar label="Downloading" value={Math.max(0.05, progress)} segments={12} stretch className="absolute inset-x-2 bottom-2" />;
}

// Multi-cell strips wrap. Keep their real height even before the art loads.
const PosterCells = memo(function PosterCells({ it, downloading }: { it: LibraryItem; downloading: boolean }) {
  return <CellStrip cells={libraryCells(it, downloading, 26)} className="mt-2" />;
});

function Shelf({ min, selecting, children }: { min?: number; selecting?: boolean; children: ReactNode }) {
  return (
    <div
      className={min ? cn("grid gap-x-6 gap-y-8", selecting && "[&_.shelf-tick]:opacity-100") : "border-t"}
      style={min ? { gridTemplateColumns: `repeat(auto-fill, minmax(min(${min}px, 42vw), 1fr))` } : undefined}
    >
      {!min && (
        <div aria-hidden className="meta hidden h-9 grid-cols-[minmax(0,1fr)_80px_60px_200px_100px_148px] items-center gap-4 border-b px-3 sm:grid">
          <span>Title</span>
          <span>Type</span>
          <span>Year</span>
          <span>Have</span>
          <span>Size</span>
          <span>Status</span>
        </div>
      )}
      {children}
    </div>
  );
}

function BarBtn({ onClick, hint, danger, children }: { onClick: (() => void) | undefined; hint?: string; danger?: boolean; children: ReactNode }) {
  return (
    <Button variant="ghost" size="sm" className={cn("shrink-0", danger && "text-destructive hover:text-destructive")} disabled={!onClick} onClick={onClick} title={hint}>
      {children}
    </Button>
  );
}

function QuickLook({
  item,
  onClose,
  status,
  getLabel,
  onGet,
}: {
  item: LibraryItem | null;
  onClose: () => void;
  status?: [string, Tone];
  getLabel?: string;
  onGet: (it: LibraryItem) => void;
}) {
  const { navigate } = useRouter();
  return (
    <Dialog open={!!item} onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-h-[calc(100dvh-2rem)] gap-0 overflow-y-auto p-0 sm:max-w-[560px]">
        {item && (
          <div className="flex min-w-0 flex-col sm:flex-row">
            <div className="aspect-[2/3] w-full shrink-0 bg-muted max-sm:max-w-[28dvh] max-sm:self-center sm:w-[180px]">
              <PosterImg src={item.poster} title={item.title} />
            </div>
            <div className="flex min-w-0 flex-1 flex-col gap-5 p-6">
              <div>
                <DialogTitle className="text-[22px] leading-tight font-medium wrap-anywhere">{item.title}</DialogTitle>
                <div className="meta mt-1 flex flex-wrap gap-x-2 wrap-anywhere">
                  <span>{item.kind === "tv" ? "Show" : "Movie"}</span>
                  {item.year ? <span>{item.year}</span> : null}
                  {item.network ? <span>{item.network}</span> : null}
                </div>
                <DialogDescription className="sr-only">Quick look at {item.title}</DialogDescription>
              </div>
              <dl className="grid grid-cols-2 gap-x-6 gap-y-3 text-sm">
                <div>
                  <dt className="meta">Status</dt>
                  <dd className="mt-1 flex items-center gap-2">
                    <Dot tone={status?.[1] ?? "none"} />
                    {status?.[0]}
                  </dd>
                </div>
                <div>
                  <dt className="meta">On disk</dt>
                  <dd className="mt-1 font-mono tabular">{item.kind === "tv" ? `${item.have} of ${item.total} episodes` : item.have ? "Yes" : "No"}</dd>
                </div>
                <div>
                  <dt className="meta">Size</dt>
                  <dd className="mt-1 font-mono tabular">{bytes(item.sizeOnDisk ?? 0)}</dd>
                </div>
                <div>
                  <dt className="meta">Monitored</dt>
                  <dd className="mt-1">{item.monitored ? "Yes" : "No"}</dd>
                </div>
              </dl>
              <div className="mt-auto flex flex-wrap gap-2">
                <Button
                  onClick={() => {
                    onClose();
                    navigate(libraryHref(item));
                  }}
                >
                  Open
                </Button>
                {getLabel && (
                  <Button variant="outline" onClick={() => onGet(item)}>
                    <Download /> {getLabel}
                  </Button>
                )}
                <Button
                  variant="outline"
                  onClick={() => {
                    onClose();
                    navigate(withPick(libraryHref(item)));
                  }}
                >
                  <ListChecks /> {item.kind === "movie" ? "Pick release manually" : "Pick releases manually"}
                </Button>
              </div>
            </div>
          </div>
        )}
      </DialogContent>
    </Dialog>
  );
}
