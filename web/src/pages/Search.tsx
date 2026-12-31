import { useEffect, useMemo, useRef, useState, type KeyboardEvent, type RefObject } from "react";
import { nearestInDirection } from "@ui-sdk/core";
import { Input, InputClear, InputGroup } from "@ui-sdk/react/input";
import { Download, Search, Star, X } from "lucide-react";
import { api, type DiscoverItem, type Kind, type LibraryItem } from "@/lib/api";
import { autoGet, errText } from "@/lib/actions";
import { cached, peek } from "@/lib/cache";
import { discoverHref, libraryHref, rankLibrary } from "@/lib/rank";
import { Link, useRouter } from "@/lib/router";
import { useStore } from "@/lib/store";
import { cn } from "@/lib/utils";
import { Button } from "@/components/ui/button";
import { Segmented } from "@/components/ui/segmented";
import { CellStrip, Empty, Kbd, Notice, PageHeader, Spinner, State, libraryCells } from "@/components/kit";
import { PosterGrid, PosterImg, ViewToggle } from "@/components/Poster";

type Result = DiscoverItem & { href: string; local?: LibraryItem };
type Scope = Kind | "all";

function resultsFor(local: LibraryItem[], remote: DiscoverItem[], scope: Scope) {
  const results = new Map<string, Result>();
  const external = new Map<string, Result>();
  for (const item of local) {
    const href = libraryHref(item);
    const result = { ...item, href, local: item, inLibrary: true, libraryId: item.id };
    results.set(href, result);
    if (item.tmdbId) external.set(`${item.kind}:${item.tmdbId}`, result);
    if (item.tvdbId) external.set(`tvdb:${item.tvdbId}`, result);
  }
  for (const item of remote) {
    if (scope !== "all" && item.kind !== scope) continue;
    const href = discoverHref(item);
    const match = results.get(href) ?? external.get(`${item.kind}:${item.tmdbId}`) ?? external.get(`tvdb:${item.tvdbId}`);
    if (match) {
      match.rating ||= item.rating;
      match.poster ||= item.poster;
      match.overview ||= item.overview;
    } else results.set(href, { ...item, href });
  }
  return Array.from(results.values());
}

type Discovery = { results: DiscoverItem[] };

function useDiscovery(term: string) {
  const key = term.length >= 2 ? `discover:${term.toLowerCase()}` : "";
  const [answer, setAnswer] = useState<{ key: string; data?: Discovery; error?: string }>();
  const [revision, setRevision] = useState(0);
  const data = key ? peek<Discovery>(key) : undefined;

  useEffect(() => {
    if (!key) return;
    let current = true;
    const timer = setTimeout(() => {
      cached(key, () => api.discover(term), 5 * 60_000).then(
        (data) => { if (current) setAnswer({ key, data }); },
        (e) => { if (current) setAnswer({ key, error: errText(e) }); },
      );
    }, data ? 0 : 150);
    return () => {
      current = false;
      clearTimeout(timer);
    };
  }, [key, term, revision]);

  const response = answer?.key === key ? answer : undefined;
  const results = data?.results ?? response?.data?.results;
  return {
    results, error: response?.error, loading: !!key && !results && !response?.error,
    retry: () => { setAnswer(undefined); setRevision((n) => n + 1); },
  };
}

const directions: Record<string, [number, number]> = {
  ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1],
};

const canGet = (item: Result): item is Result & { tmdbId: number } => item.kind === "movie" && !item.inLibrary && !!item.tmdbId;
const pageSize = 24;

export function SearchPage({ inputRef }: { inputRef: RefObject<HTMLInputElement | null> }) {
  const { search, navigate } = useRouter();
  const { library, libraryLoaded, reloadActivity, reloadLibrary } = useStore();
  const q = search.get("q") ?? "";
  const term = q.trim();
  const kind = search.get("kind");
  const scope: Scope = kind === "tv" || kind === "movie" ? kind : "all";
  const list = search.get("view") === "list";
  const update = (key: string, value: string) => {
    const params = new URLSearchParams(search);
    if (value) params.set(key, value);
    else params.delete(key);
    navigate(params.size ? `/search?${params}` : "/search", { replace: true });
  };

  const { results, loading, error, retry } = useDiscovery(term);
  const scoped = useMemo(() => scope === "all" ? library : library.filter((it) => it.kind === scope), [library, scope]);
  const [expanded, setExpanded] = useState<{ term: string; scope: Scope; count: number }>();
  const count = expanded?.term === term && expanded.scope === scope ? expanded.count : pageSize;
  const local = useMemo(() => term ? rankLibrary(scoped, term, count + 1) : scoped.slice(0, 12), [scoped, term, count]);
  const more = local.length > count;
  const items = useMemo(() => resultsFor(local.slice(0, count), results ?? [], scope), [local, count, results, scope]);
  const shelf = useRef<HTMLDivElement>(null);
  const [getting, setGetting] = useState<Set<string>>(new Set());
  const get = async (item: Result) => {
    if (!canGet(item) || getting.has(item.href)) return;
    setGetting((s) => new Set(s).add(item.href));
    const res = await autoGet({ kind: "movie", movies: [item.tmdbId] }, item.title);
    setGetting((s) => {
      const next = new Set(s);
      next.delete(item.href);
      return next;
    });
    if (res) {
      reloadActivity();
      setTimeout(() => reloadLibrary(), 1200);
    }
  };

  const move = (e: KeyboardEvent<HTMLAnchorElement>, item: Result) => {
    if (e.key === "Escape") return inputRef.current?.focus();
    if (e.key === "Enter" && (e.metaKey || e.ctrlKey) && canGet(item)) {
      e.preventDefault();
      if (!e.repeat) get(item);
      return;
    }
    const direction = directions[e.key];
    if (!direction || e.altKey || e.ctrlKey || e.metaKey) return;
    e.preventDefault();
    const links = Array.from(shelf.current!.querySelectorAll("a"));
    const next = nearestInDirection(e.currentTarget.getBoundingClientRect(),
      links.map((link) => ({ key: link.href, rect: link.getBoundingClientRect() })), direction);
    if (next) links.find((link) => link.href === next)?.focus();
    else if (e.key === "ArrowUp") inputRef.current?.focus();
  };

  const cards = items.map((item) => (
    <div key={item.href} className={cn("group flex min-w-0", list ? "items-center gap-3 border-b py-3" : "flex-col")}>
      <Link
        to={item.href}
        onKeyDown={(e) => move(e, item)}
        className={cn("min-w-0 flex-1 scroll-m-24 rounded-sm outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-4 focus-visible:ring-offset-background", list && "flex items-center gap-4")}
      >
        <div aria-hidden className={cn("aspect-[2/3] shrink-0 overflow-hidden rounded-sm bg-muted", list ? "w-14" : "w-full")}>
          <PosterImg src={item.poster} title={item.title} year={item.year} />
        </div>
        <div className={cn("min-w-0", !list && "mt-2")}>
          <div className="line-clamp-2 text-sm font-medium break-words group-hover:text-paper" title={item.title}>{item.title}</div>
          <div className="meta mt-1 flex flex-wrap items-center gap-x-2">
            {item.kind === "tv" ? "Show" : "Movie"}
            {item.year ? <span>· {item.year}</span> : null}
            {item.rating && item.rating > 0 ? (
              <span className={cn("inline-flex items-center gap-1 font-mono text-foreground", !list && "ml-auto")}>
                <Star aria-hidden className="size-3" fill="currentColor" />
                <span className="sr-only">Rating </span>{item.rating.toFixed(1)}<span className="sr-only"> out of 10</span>
              </span>
            ) : null}
          </div>
          {list && item.overview && <p className="mt-1 line-clamp-2 max-w-prose text-[13px] text-muted-foreground">{item.overview}</p>}
        </div>
      </Link>
      <div className={cn("flex shrink-0 items-center gap-2 empty:hidden", list ? "flex-col sm:flex-row" : "mt-2 flex-wrap")}>
        {item.local ? (
          <span className="meta flex flex-wrap items-center gap-2">
            <CellStrip cells={libraryCells(item.local, false, 6)} />
            {term && "In library"}
          </span>
        ) : item.inLibrary ? <State tone="none">In library</State> : item.requested && <State tone="live">Requested</State>}
        {canGet(item) && (
          <Button variant="outline" size="sm" disabled={getting.has(item.href)} aria-label={`Get ${item.title}`} onClick={() => get(item)}>
            {getting.has(item.href) ? <Spinner /> : <Download />} Get
          </Button>
        )}
      </div>
    </div>
  ));

  return (
    <div className="flex flex-col gap-6">
      <PageHeader title="Search">
        <ViewToggle view={list ? "list" : "grid"} onChange={(v) => update("view", v === "grid" ? "" : v)} />
      </PageHeader>
      <InputGroup className="flex h-12 items-center gap-3 rounded-sm bg-card px-4 text-muted-foreground has-[:focus-visible]:ring-2 has-[:focus-visible]:ring-ring">
        <Search className="size-5 shrink-0" aria-hidden />
        <Input
          ref={inputRef}
          autoFocus
          type="search"
          aria-label="Find a show or movie"
          placeholder="Find a show or movie"
          autoComplete="off"
          value={q}
          onValueChange={(v) => update("q", v)}
          onKeyDown={(e) => {
            if (e.nativeEvent.isComposing) return;
            if (e.key === "Escape") {
              e.preventDefault();
              if (q) update("q", "");
              else e.currentTarget.blur();
            } else if (e.key === "ArrowDown" && items.length) {
              e.preventDefault();
              shelf.current?.querySelector("a")?.focus();
            } else if (e.key === "Enter" && term && items.length) {
              e.preventDefault();
              if (e.metaKey || e.ctrlKey) {
                if (!e.repeat) get(items[0]);
              } else navigate(items[0].href);
            }
          }}
          className="h-full min-w-0 flex-1 bg-transparent text-base text-foreground outline-none placeholder:text-muted-foreground [&::-webkit-search-cancel-button]:hidden"
        />
        {loading && <Spinner label="Searching" />}
        {!q && <Kbd className="hidden md:inline-flex">/</Kbd>}
        <InputClear aria-label="Clear search" className="grid size-8 cursor-pointer place-items-center rounded-sm hover:bg-accent hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring">
          <X className="size-4" />
        </InputClear>
      </InputGroup>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <Segmented<Scope>
          label="Title type"
          value={scope}
          options={[["all", "All"], ["tv", "Shows"], ["movie", "Movies"]]}
          onChange={(value) => update("kind", value === "all" ? "" : value)}
        />
        <span role="status" className="meta">
          {!libraryLoaded ? "Loading library…" : !term ? "In your library" : loading ? "Searching…" : `${items.length}${more ? "+" : ""} ${items.length === 1 ? "title" : "titles"}`}
        </span>
      </div>
      {error && <Notice tone="bad">Couldn’t search outside the library. {error} <Button variant="link" size="sm" onClick={retry}>Retry</Button></Notice>}
      {!items.length && libraryLoaded && !loading && !error && (
        <Empty>
          {!term ? "Type a title to search for shows and movies." : term.length < 2 ? "Type one more character to search outside your library." : `No matches for “${term}”.`}
        </Empty>
      )}
      <div ref={shelf}>
        {list ? cards : <PosterGrid min={164}>{cards}</PosterGrid>}
      </div>
      {more && (
        <Button variant="outline" className="self-center" onClick={() => setExpanded({ term, scope, count: count + pageSize })}>
          Show more from your library
        </Button>
      )}
    </div>
  );
}
