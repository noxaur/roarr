import { useCallback, useDeferredValue, useEffect, useMemo, useRef, useState, type MouseEvent, type ReactNode } from "react";
import { Check, ChevronDown, Copy, Download, ExternalLink, Eye, FolderSync, LayoutGrid, List, ListChecks, Pin, Radar, Search, Trash2, X } from "lucide-react";
import { toast } from "sonner";
import { api, type LibraryItem } from "@/lib/api";
import { autoGet, run } from "@/lib/actions";
import { copyText } from "@/lib/copy";
import { bytes, fold } from "@/lib/format";
import { libraryHref } from "@/lib/rank";
import { Link, useRouter } from "@/lib/router";
import { usePointerSelect } from "@/lib/select";
import { ARR_KEEPERS, appNames } from "@/lib/keeper";
import { keyIsBusy, useShell } from "@/lib/shell";
import { isActive, useStore } from "@/lib/store";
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
import { TORRENT_OPTION, useConfirm } from "@/components/Confirm";
import { Bar, CellStrip, Dot, Empty, Kbd, Notice, SameWidth, libraryCells, type Tone } from "@/components/kit";
import { SelectionBar } from "@/components/Manage";
import { PosterImg } from "@/components/Poster";

type Filter = "all" | "missing" | "downloading" | "unmonitored" | "pinned";
type Kind = LibraryItem["kind"];
type Sort = "title" | "year" | "missing" | "size";
type View = "grid" | "list";
type Size = "s" | "m" | "l";

const FILTERS: [Filter, string][] = [
  ["all", "Everything"],
  ["missing", "Missing"],
  ["downloading", "Downloading"],
  ["unmonitored", "Not monitored"],
  ["pinned", "Pinned"],
];
const SORTS: [Sort, string][] = [
  ["title", "Title A–Z"],
  ["year", "Newest first"],
  ["missing", "Most missing"],
  ["size", "Largest on disk"],
];
const MIN: Record<Size, number> = { s: 124, m: 164, l: 224 };

const missingOf = (it: LibraryItem) => Math.max(0, it.total - it.have);
const plural = (n: number, w: string) => `${n} ${w}${n === 1 ? "" : "s"}`;
const KIND_NAME: Record<Kind, string> = { tv: "Show", movie: "Movie", music: "Artist", audiobook: "Author" };
const PAGE_NAME: Record<Kind, string> = { tv: "Shows", movie: "Movies", music: "Music", audiobook: "Audiobooks" };
/** What a title's items are called: "episode", "album", "book"; a movie is its own item. */
const UNIT: Record<Kind, string> = { tv: "episode", movie: "", music: "album", audiobook: "book" };
/** Nothing monitors music or audiobooks yet. */
const unmonitorable = (k: Kind) => k === "music" || k === "audiobook";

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

function usePinned(): [Set<string>, (next: Set<string>) => void] {
  const [p, setP] = useState<Set<string>>(() => {
    try {
      return new Set(JSON.parse(localStorage.getItem("roarr.pinned") ?? "[]"));
    } catch {
      return new Set();
    }
  });
  const set = useCallback((next: Set<string>) => {
    try {
      localStorage.setItem("roarr.pinned", JSON.stringify([...next]));
    } catch {
      /* private mode */
    }
    setP(next);
  }, []);
  return [p, set];
}

export function Home({ kind }: { kind?: Kind }) {
  const { library, libraryLoaded, libraryErrors, activity, reloadLibrary, patchLibrary, reloadActivity, appStatus } = useStore();
  const keepers = appStatus?.library ?? ARR_KEEPERS;
  const appsOf = (xs: LibraryItem[]) => appNames(keepers, xs.map((i) => i.kind));
  const { navigate, search } = useRouter();
  const { openSearch, toggleDownloads, openShortcuts } = useShell();
  const confirm = useConfirm();

  const [filter, setFilter] = useStored<Filter>("roarr.filter", "all", FILTERS.map((f) => f[0]));
  const [sort, setSort] = useStored<Sort>("roarr.sort", "title", SORTS.map((s) => s[0]));
  const [view, setView] = useStored<View>("roarr.view", "grid", ["grid", "list"]);
  const [size, setSize] = useStored<Size>("roarr.size", "m", ["s", "m", "l"]);
  const [pinned, setPinned] = usePinned();
  const [find, setFind] = useState("");
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [cursor, setCursor] = useState<string | null>(null);
  const [peek, setPeek] = useState<LibraryItem | null>(null);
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

  // Progress of every title that is downloading right now.
  const progress = useMemo(() => {
    const m = new Map<string, number>();
    for (const a of activity) if (a.href && isActive(a)) m.set(a.href, Math.max(m.get(a.href) ?? 0, a.progress));
    return m;
  }, [activity]);
  const isDownloading = useCallback((it: LibraryItem) => progress.has(libraryHref(it)), [progress]);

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
      if (q && ![it.title, ...(it.aliases ?? []), String(it.year ?? "")].some((t) => fold(t).includes(q))) return false;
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
    return library.filter(keep).sort((a, b) => Number(pinned.has(b.key)) - Number(pinned.has(a.key)) || by[sort](a, b));
  }, [library, findLater, filter, sort, pinned, isDownloading, kind]);

  const byKey = useMemo(() => new Map(library.map((i) => [i.key, i])), [library]);
  // Selection survives filtering but never points at titles that are gone.
  useEffect(() => {
    setSelected((s) => {
      const n = new Set([...s].filter((k) => byKey.has(k)));
      return n.size === s.size ? s : n;
    });
  }, [byKey]);

  const pointer = usePointerSelect({ selected, onChange: setSelected });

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
  const getMissing = async (xs: LibraryItem[]) => {
    const todo = xs.filter((it) => missingOf(it) > 0 && !isDownloading(it));
    if (!todo.length) return toast("Nothing missing there");
    for (const it of todo) {
      if (it.kind === "tv") await autoGet({ kind: "tv", seriesId: it.id }, `the missing episodes of ${it.title}`);
      else if (it.kind === "music" || it.kind === "audiobook") await autoGet({ kind: it.kind, artistId: it.id }, `the missing ${UNIT[it.kind]}s of ${it.title}`);
      else if (it.tmdbId) await autoGet({ kind: "movie", movies: [it.tmdbId] }, it.title);
    }
    reloadActivity();
    setTimeout(() => reloadLibrary(), 1500);
  };

  // The shelf changes at once; titles the server refuses flip back.
  const setMonitored = async (xs: LibraryItem[], on: boolean, quiet = false) => {
    const was = new Map(xs.map((it) => [it.key, it.monitored]));
    patchLibrary(was.keys(), { monitored: on });
    if (!quiet) {
      const what = xs.length === 1 ? xs[0].title : plural(xs.length, "title");
      done(on ? `Monitoring ${what}` : `Stopped monitoring ${what}`, () => setMonitored(xs, !on, true));
    }
    const ok = await Promise.all(xs.map((it) => api.patchTitle(it.kind, it.id, { monitored: on }).then(() => true, () => false)));
    const failed = xs.filter((_, i) => !ok[i]);
    for (const it of failed) patchLibrary([it.key], { monitored: was.get(it.key) });
    if (failed.length) toast.error(`${failed.length} of ${xs.length} could not be changed`);
    reloadLibrary(true);
  };
  const toggleMonitor = (all: LibraryItem[]) => {
    const xs = all.filter((it) => !unmonitorable(it.kind));
    if (!xs.length) return;
    setMonitored(xs, !xs.every((i) => i.monitored));
  };

  const togglePin = (xs: LibraryItem[]) => {
    if (!xs.length) return;
    const before = new Set(pinned);
    const unpin = xs.every((i) => pinned.has(i.key));
    const n = new Set(pinned);
    xs.forEach((i) => (unpin ? n.delete(i.key) : n.add(i.key)));
    setPinned(n);
    done(`${unpin ? "Unpinned" : "Pinned"} ${xs.length === 1 ? xs[0].title : plural(xs.length, "title")}`, () => setPinned(before));
  };

  const command = (xs: LibraryItem[], name: "search" | "refresh") => {
    if (!xs.length) return;
    run(
      name === "search" ? `Asking ${appsOf(xs)} to search…` : "Asking for a rescan…",
      () => Promise.all(xs.map((it) => api.titleCommand(it.kind, it.id, name))),
      name === "search" ? `Search started for ${xs.length === 1 ? xs[0].title : plural(xs.length, "title")}` : "Rescan started",
    ).then((ok) => ok && name === "refresh" && setTimeout(() => reloadLibrary(true), 2500));
  };

  const remove = async (xs: LibraryItem[]) => {
    if (!xs.length) return;
    const one = xs.length === 1 ? xs[0] : null;
    const a = await confirm({
      title: one ? `Remove ${one.title}?` : `Remove ${plural(xs.length, "title")}?`,
      body: <p>{appsOf(xs)} forget{appsOf(xs).includes(" and ") ? "" : "s"} about {one ? "it" : "them"}. Getting something later adds {one ? "it" : "them"} back.</p>,
      options: [{ id: "files", label: "Delete the files from disk too" }, ...(xs.some((i) => keepers[i.kind] === "roarr") ? [TORRENT_OPTION] : [])],
      confirm: one ? `Remove from ${appsOf(xs)}` : `Remove ${xs.length}`,
      danger: true,
    });
    if (!a) return;
    const ok = await run(
      `Removing ${one ? one.title : plural(xs.length, "title")}…`,
      () => Promise.all(xs.map((it) => api.removeTitle(it.kind, it.id, a.checked.files, a.checked.files && a.checked.torrent))),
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
  const selectAll = () => setSelected(new Set(items.map((i) => i.key)));
  const invert = () => setSelected(new Set(items.filter((i) => !selected.has(i.key)).map((i) => i.key)));

  const onItemClick = (e: MouseEvent, it: LibraryItem) => {
    if (pointer.swallowClick()) return e.preventDefault();
    const tick = (e.target as HTMLElement).closest("[data-tick]");
    if (e.shiftKey) {
      e.preventDefault();
      return toggle(it.key, true);
    }
    if (e.metaKey || e.ctrlKey || tick || selected.size > 0) {
      e.preventDefault();
      return toggle(it.key);
    }
    setCursor(it.key);
  };

  // ---------- keyboard ----------
  const focusKey = (key: string) => {
    setCursor(key);
    shelf.current?.querySelector<HTMLElement>(`[data-sel="${CSS.escape(key)}"]`)?.focus({ preventScroll: false });
  };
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

  const keyState = useRef({ items, cursor, selected, peek });
  keyState.current = { items, cursor, selected, peek };
  const actions = useRef({ getMissing, toggleMonitor, togglePin, remove, copyTitle, toggle, selectAll, invert, focusKey, columns, targetsOf });
  actions.current = { getMissing, toggleMonitor, togglePin, remove, copyTitle, toggle, selectAll, invert, focusKey, columns, targetsOf };

  useEffect(() => {
    const on = (e: KeyboardEvent) => {
      const { items, cursor, selected, peek } = keyState.current;
      const A = actions.current;
      if (e.key === "Escape" && !document.querySelector("[role=dialog],[role=alertdialog],[role=menu]")) {
        if (document.activeElement === findRef.current) {
          setFind("");
          findRef.current?.blur();
        } else if (selected.size) setSelected(new Set());
        return;
      }
      // A key a focused control already used (arrows in a segmented control) is not a library shortcut.
      if (keyIsBusy(e) || e.altKey || e.defaultPrevented) return;
      const mod = e.metaKey || e.ctrlKey;
      const k = e.key.length === 1 ? e.key.toLowerCase() : e.key;
      let i = items.findIndex((x) => x.key === cursor);
      const cur = i >= 0 ? items[i] : undefined;
      if (mod) {
        if (k === "a") {
          e.preventDefault();
          A.selectAll();
        } else if (k === "c" && cur && !getSelection()?.toString()) {
          e.preventDefault();
          A.copyTitle(cur);
        }
        return;
      }
      if (i < 0) i = -1;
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
        " ": () => cur && setPeek(peek ? null : cur),
        g: () => A.getMissing(targets()),
        m: () => A.toggleMonitor(targets()),
        p: () => A.togglePin(targets()),
        i: () => A.invert(),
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
          <ContextMenuItem onSelect={() => setPeek(menuOne)}>
            <Eye /> Quick look <ContextMenuShortcut>Space</ContextMenuShortcut>
          </ContextMenuItem>
          <ContextMenuItem onSelect={() => open(libraryHref(menuOne), "_blank")}>
            <ExternalLink /> Open in new tab
          </ContextMenuItem>
        </>
      )}
      <ContextMenuSeparator />
      {menuTargets.some((i) => missingOf(i) > 0) && (
        <ContextMenuItem onSelect={() => getMissing(menuTargets)}>
          <Download /> {menuOne ? (menuOne.kind === "movie" ? "Get it" : `Get ${plural(missingOf(menuOne), `missing ${UNIT[menuOne.kind]}`)}`) : "Get everything missing"}
          <ContextMenuShortcut>G</ContextMenuShortcut>
        </ContextMenuItem>
      )}
      {menuOne && (
        <ContextMenuItem onSelect={() => navigate(`${libraryHref(menuOne)}?pick=1`)}>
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
      {menuTargets.some((i) => !unmonitorable(i.kind)) && (
        <ContextMenuItem onSelect={() => toggleMonitor(menuTargets)}>
          <Eye /> {menuTargets.every((i) => i.monitored) ? "Stop monitoring" : "Monitor"} <ContextMenuShortcut>M</ContextMenuShortcut>
        </ContextMenuItem>
      )}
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
      <ContextMenuItem onSelect={() => run(`Refreshing from ${appNames(keepers)}…`, () => reloadLibrary(true), "Library is up to date")}>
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
      <ContextMenuItem onSelect={selectAll}>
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
  const status = (it: LibraryItem): [string, Tone] => {
    if (isDownloading(it)) return ["Downloading", "live"];
    const miss = missingOf(it);
    if (miss > 0) return [it.kind === "movie" ? "Missing" : `${miss} missing`, it.monitored ? "miss" : "none"];
    return ["On disk", "have"];
  };
  const selItems = targetsOf(null);

  return (
    <div className="flex flex-col gap-6">
      <header className="flex flex-wrap items-center justify-between gap-x-8 gap-y-4">
        <h1 className="text-[24px] leading-8 font-semibold">{kind ? PAGE_NAME[kind] : "Library"}</h1>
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
          <Button variant="outline" size="sm" className="h-8" onClick={() => (selected.size ? setSelected(new Set()) : selectAll())}>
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
        {FILTERS.filter(([k]) => k === "all" || counts[k] > 0 || k === filter).map(([k, l], n) => (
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
      </div>

      <ContextMenu onOpenChange={(o) => !o && setMenuFor(null)}>
        <ContextMenuTrigger asChild>
          <div ref={shelf} onMouseDown={pointer.onMouseDown} onContextMenuCapture={onMenuCapture} className="min-h-[50vh] select-none">
            {!libraryLoaded ? (
              <Grid min={MIN[size]}>
                {Array.from({ length: 12 }, (_, i) => (
                  <div key={i}>
                    <Skeleton className="aspect-[2/3]" />
                    <Skeleton className="mt-3 h-4 w-3/4" />
                  </div>
                ))}
              </Grid>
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
            ) : view === "grid" ? (
              <Grid min={MIN[size]}>
                {items.map((it) => {
                  const sel = selected.has(it.key);
                  const p = progress.get(libraryHref(it));
                  return (
                    <Link
                      key={it.key}
                      to={libraryHref(it)}
                      data-sel={it.key}
                      draggable={false}
                      onClick={(e) => onItemClick(e, it)}
                      onFocus={() => setCursor(it.key)}
                      className={cn("group -m-2 block min-w-0 rounded-[2px] p-2 outline-none focus-visible:ring-2 focus-visible:ring-ring/60", cursor === it.key && "bg-card")}
                    >
                      <div className={cn("relative aspect-[2/3] overflow-hidden rounded-[2px] bg-muted", sel && "ring-2 ring-white ring-offset-2 ring-offset-background")}>
                        <PosterImg src={it.poster} title={it.title} year={it.year} />
                        <span
                          data-tick
                          aria-hidden
                          className={cn(
                            "absolute top-2 right-2 grid size-5 place-items-center rounded-[2px] border-2 border-white/80 bg-black/40 text-transparent opacity-0 transition-opacity group-hover:opacity-100",
                            selected.size > 0 && "opacity-100",
                            sel && "border-white bg-white text-black opacity-100",
                          )}
                        >
                          <Check className="size-3" strokeWidth={3} />
                        </span>
                        {pinned.has(it.key) && (
                          <span className="absolute top-2 left-2 grid size-5 place-items-center rounded-[2px] bg-black/60 text-white" title="Pinned">
                            <Pin className="size-3" fill="currentColor" />
                          </span>
                        )}
                        {p !== undefined && <Bar label="Downloading" value={Math.max(0.05, p)} segments={12} stretch className="absolute inset-x-2 bottom-2" />}
                      </div>
                      <div className="mt-2 truncate text-[14px] font-medium" title={it.title}>
                        {it.title}
                      </div>
                      <CellStrip cells={libraryCells(it, p !== undefined, 26)} className="mt-2" />
                      {sel && <span className="sr-only">, selected</span>}
                    </Link>
                  );
                })}
              </Grid>
            ) : (
              <div role="table" className="border-t">
                <div role="row" className="meta hidden h-9 grid-cols-[minmax(0,1fr)_80px_60px_200px_100px_148px] items-center gap-4 border-b px-3 sm:grid">
                  <span>Title</span>
                  <span>Type</span>
                  <span>Year</span>
                  <span>Have</span>
                  <span>Size</span>
                  <span>Status</span>
                </div>
                {items.map((it) => {
                  const [label, dot] = status(it);
                  const sel = selected.has(it.key);
                  return (
                    <Link
                      key={it.key}
                      to={libraryHref(it)}
                      data-sel={it.key}
                      draggable={false}
                      aria-selected={sel}
                      role="row"
                      onClick={(e) => onItemClick(e, it)}
                      onFocus={() => setCursor(it.key)}
                      className={cn(
                        "grid h-12 grid-cols-[minmax(0,1fr)_112px] items-center gap-4 border-b px-3 outline-none hover:bg-card focus-visible:bg-accent sm:grid-cols-[minmax(0,1fr)_80px_60px_200px_100px_148px]",
                        cursor === it.key && "bg-accent",
                        sel && "bg-card",
                      )}
                    >
                      <span className="flex min-w-0 items-center gap-3">
                        <span
                          data-tick
                          aria-hidden
                          className={cn("grid size-4 shrink-0 place-items-center rounded-[2px] border border-muted-foreground/70 text-transparent", sel && "border-white bg-white text-black")}
                        >
                          <Check className="size-3" strokeWidth={3} />
                        </span>
                        <span className="h-8 w-5 shrink-0 overflow-hidden rounded-[2px] bg-muted">
                          <PosterImg src={it.poster} title={it.title} />
                        </span>
                        <span className="truncate text-sm font-medium">{it.title}</span>
                        {pinned.has(it.key) && <Pin className="size-3 shrink-0 text-muted-foreground" fill="currentColor" />}
                      </span>
                      <span className="hidden text-[13px] text-muted-foreground sm:block">{KIND_NAME[it.kind]}</span>
                      <span className="hidden font-mono text-xs text-muted-foreground sm:block">{it.year ?? ""}</span>
                      <CellStrip cells={libraryCells(it, isDownloading(it), 16)} className="hidden sm:flex" />
                      <span className="hidden font-mono text-xs text-muted-foreground tabular sm:block">{bytes(it.sizeOnDisk ?? 0)}</span>
                      <span className="flex items-center gap-2 text-[13px] text-muted-foreground">
                        <Dot tone={dot} />
                        <span className="truncate">{label}</span>
                      </span>
                    </Link>
                  );
                })}
              </div>
            )}
          </div>
        </ContextMenuTrigger>
        <ContextMenuContent className="w-64">{menuFor ? titleMenu : libraryMenu}</ContextMenuContent>
      </ContextMenu>

      {pointer.box && <div className="marquee" style={{ left: pointer.box.x, top: pointer.box.y, width: pointer.box.w, height: pointer.box.h }} />}

      <SelectionBar count={selected.size} onClear={() => setSelected(new Set())}>
        <BarBtn onClick={selectAll}>All</BarBtn>
        <BarBtn onClick={invert} hint="I">
          Invert
        </BarBtn>
        <span className="mx-1 h-5 w-px shrink-0 bg-border" />
        <Button size="sm" className="shrink-0" disabled={!selItems.some((i) => missingOf(i) > 0)} onClick={() => getMissing(selItems)}>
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
        onClose={() => setPeek(null)}
        status={peek ? status(peek) : undefined}
        downloading={peek ? isDownloading(peek) : false}
        onGet={(it) => {
          setPeek(null);
          getMissing([it]);
        }}
      />
    </div>
  );
}

function Grid({ min, children }: { min: number; children: ReactNode }) {
  return (
    <div className="grid gap-x-6 gap-y-8" style={{ gridTemplateColumns: `repeat(auto-fill, minmax(min(${min}px, 42vw), 1fr))` }}>
      {children}
    </div>
  );
}

function BarBtn({ onClick, hint, danger, children }: { onClick: () => void; hint?: string; danger?: boolean; children: ReactNode }) {
  return (
    <Button variant="ghost" size="sm" className={cn("shrink-0", danger && "text-destructive hover:text-destructive")} onClick={onClick} title={hint}>
      {children}
    </Button>
  );
}

function QuickLook({
  item,
  onClose,
  status,
  downloading,
  onGet,
}: {
  item: LibraryItem | null;
  onClose: () => void;
  status?: [string, Tone];
  downloading: boolean;
  onGet: (it: LibraryItem) => void;
}) {
  const { navigate } = useRouter();
  return (
    <Dialog open={!!item} onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="gap-0 overflow-hidden p-0 sm:max-w-[560px]">
        {item && (
          <div className="flex flex-col sm:flex-row">
            <div className="aspect-[2/3] w-full shrink-0 bg-muted sm:w-[180px]">
              <PosterImg src={item.poster} title={item.title} year={item.year} />
            </div>
            <div className="flex min-w-0 flex-1 flex-col gap-5 p-6">
              <div>
                <DialogTitle className="text-[22px] leading-tight font-medium">{item.title}</DialogTitle>
                <div className="meta mt-1 flex gap-x-2">
                  <span>{KIND_NAME[item.kind]}</span>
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
                  <dd className="mt-1 font-mono tabular">{item.kind === "movie" ? (item.have ? "Yes" : "No") : `${item.have} of ${item.total} ${UNIT[item.kind]}s`}</dd>
                </div>
                <div>
                  <dt className="meta">Size</dt>
                  <dd className="mt-1 font-mono tabular">{bytes(item.sizeOnDisk ?? 0)}</dd>
                </div>
                {!unmonitorable(item.kind) && (
                  <div>
                    <dt className="meta">Monitored</dt>
                    <dd className="mt-1">{item.monitored ? "Yes" : "No"}</dd>
                  </div>
                )}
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
                {missingOf(item) > 0 && !downloading && (
                  <Button variant="outline" onClick={() => onGet(item)}>
                    <Download /> {item.kind === "movie" ? "Get it" : `Get ${missingOf(item)} missing`}
                  </Button>
                )}
                <Button
                  variant="outline"
                  onClick={() => {
                    onClose();
                    navigate(`${libraryHref(item)}?pick=1`);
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
