import { memo, useCallback, useEffect, useMemo, useState, type ReactNode } from "react";
import { ArrowDown, ArrowUp, Check, CircleHelp, ExternalLink } from "lucide-react";
import type { GrabResult, Release } from "@/lib/api";
import { age, bytes, epCode, plural } from "@/lib/format";
import { codecName, langCode, langsOf, resName } from "@/lib/langs";
import { fitScore, isPack, manualPick, sheetSelection, type Grabber, type Kind, type LivePlan } from "@/lib/releases";
import { useRouter } from "@/lib/router";
import type { SearchState } from "@/lib/useSearch";
import { cn } from "@/lib/utils";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Sheet, SheetContent, SheetDescription, SheetTitle } from "@/components/ui/sheet";
import { useGetPress } from "./Title";
import { CellStrip, Notice, Spec, Spinner, type Tone } from "./kit";

type SortKey = "best" | "res" | "size" | "seeders" | "age";
type AudioFilter = "any" | "en" | "multi" | `lang:${string}`;
type SubsFilter = "any" | "en" | "tagged" | "none";
type Shape = "all" | "packs" | "singles";

export function useReleaseSheet() {
  const { path, search, navigate } = useRouter();
  const pick = search.get("pick") === "1";
  const [open, setOpen] = useState(pick);
  useEffect(() => {
    if (!pick) return;
    setOpen(true);
    const rest = new URLSearchParams(search);
    rest.delete("pick");
    navigate(path + (rest.size ? `?${rest}` : ""), { replace: true });
  }, [pick, path, search, navigate]);
  return [open, setOpen] as const;
}

export interface ReleaseSheetProps {
  open: boolean;
  onOpenChange: (o: boolean) => void;
  title: string;
  /** Short line under the title: "S02E08, S02E09". */
  detail?: string;
  kind: Kind;
  state: SearchState;
  plan: LivePlan;
  wanted: number[];
  grabber: Grabber;
  confirmReplacements: (ids: number[]) => Promise<boolean>;
  watchFirst?: boolean;
  epLabel?: (id: number) => string;
  movieLabel?: (tmdb: number) => string;
  /** The seasons the selection touches, as cells: each release lights the ones it covers. */
  cells?: { id: number; tone: Tone }[];
  /** Column label for the cells: "S02". */
  cellsLabel?: string;
}

/** The season's cells, unlit where this release does not cover them. */
const Covers = memo(function Covers({ ids, cells }: { ids?: number[]; cells: { id: number; tone: Tone }[] }) {
  const covers = new Set(ids);
  return <CellStrip cells={cells.map((c) => covers.has(c.id) ? c.tone : "none")} />;
});

/**
 * Every release the indexers returned for the current selection, as a
 * comparison table: what you would get (resolution, source, video, audio,
 * languages, subtitles), what it costs (size, seeders) and why roarr did or
 * did not pick it. Filters narrow, headers sort, a row expands for detail.
 */
export function ReleaseSheet(p: ReleaseSheetProps) {
  const { state, plan, grabber } = p;
  const [submitting, setSubmitting] = useState(false);
  const busy = submitting || grabber.busy.size > 0;
  const [sort, setSort] = useState<{ key: SortKey; dir: 1 | -1 }>({ key: "best", dir: -1 });
  const [res, setRes] = useState<Set<number>>(new Set());
  const [audio, setAudio] = useState<AudioFilter>("any");
  const [subs, setSubs] = useState<SubsFilter>("any");
  const [shape, setShape] = useState<Shape>("all");
  const [showRejected, setShowRejected] = useState(false);
  const [expanded, setExpanded] = useState<string | null>(null);
  const [limit, setLimit] = useState(60);
  const want = useMemo(() => new Set(p.wanted), [p.wanted]);
  const picks = useMemo(() => new Map(plan.picks.map((x) => [x.release.key, x.fills])), [plan.picks]);
  const [manual, setManual] = useState<Set<string> | null>(null);
  const chosen = manual ?? picks;
  const scope = p.wanted.join(",");
  useEffect(() => setManual(null), [scope]);
  const choose = useCallback((key: string, on: boolean) => {
    setManual((prior) => {
      const next = new Set(prior ?? picks.keys());
      if (on) next.add(key);
      else next.delete(key);
      return next;
    });
  }, [picks]);

  // Keep selected resolutions available to untick when the scope changes.
  const facets = useMemo(() => {
    const r = new Set(res);
    const langs = new Set<string>();
    for (const x of plan.all) {
      if (x.info.resolution) r.add(x.info.resolution);
      for (const l of x.info.languages ?? []) langs.add(l);
    }
    return { res: [...r].sort((a, b) => b - a), langs: [...langs].sort() };
  }, [plan.all, res]);

  const rejectedCount = plan.all.filter((r) => r.rejected).length;
  const allRejected = state.done && rejectedCount > 0 && rejectedCount === plan.all.length;
  const clearFilters = () => {
    setRes(new Set());
    setAudio("any");
    setSubs("any");
    setShape("all");
  };
  useEffect(() => {
    if (p.open && allRejected) {
      setShowRejected(true);
      clearFilters();
    }
  }, [p.open, allRejected]);
  const list = useMemo(() => {
    const xs = plan.all.filter((r) => {
      if (!showRejected && r.rejected) return false;
      if (res.size && !res.has(r.info.resolution ?? 0)) return false;
      const l = langsOf(r.info);
      if (audio === "en" && l.english === "no") return false;
      if (audio === "multi" && !l.audio.includes("Multi")) return false;
      if (audio.startsWith("lang:") && !l.audio.includes(audio.slice(5))) return false;
      if (subs === "en" && !l.subs.includes("English") && !l.subs.includes("Multi")) return false;
      if (subs === "tagged" && !l.subbed) return false;
      if (subs === "none" && l.subbed) return false;
      if (p.kind === "tv" && shape !== "all" && isPack(r) !== (shape === "packs")) return false;
      return true;
    });
    const fit = new Map(sort.key === "best" ? xs.map((r) => [r.key, fitScore(r, want, p.kind)]) : []);
    const by: Record<SortKey, (a: Release, b: Release) => number> = {
      best: (a, b) => fit.get(a.key)! - fit.get(b.key)! || a.seeders - b.seeders,
      res: (a, b) => (a.info.resolution ?? 0) - (b.info.resolution ?? 0),
      size: (a, b) => a.size - b.size,
      seeders: (a, b) => a.seeders - b.seeders,
      age: (a, b) => b.ageHours - a.ageHours,
    };
    const f = by[sort.key];
    return xs.sort((a, b) => Number(a.rejected) - Number(b.rejected) || sort.dir * f(a, b));
  }, [plan.all, showRejected, res, audio, subs, shape, sort, p.kind, want]);

  const firstRejected = p.open && allRejected && showRejected ? list[0]?.key : undefined;
  useEffect(() => {
    if (firstRejected) setExpanded(firstRejected);
  }, [firstRejected]);

  const bestScore = plan.picks.length ? Math.max(...plan.picks.map((x) => x.release.score)) : 0;
  const indexers = [...state.indexers.values()];
  const live = indexers.filter((i) => !i.disabled);
  const answered = live.filter((i) => i.answered >= i.queries).length;
  const failed = live.filter((i) => i.answered >= i.queries && i.errors.length > 0 && i.errors.length >= i.answered);
  const { selected, hidden, picksToGrab } = sheetSelection(plan, list, chosen, grabber.results, grabber.pendingPicks);
  const missing = plan.missing;
  const missingLabel = p.kind === "movie" ? p.movieLabel : p.epLabel;
  const unit = p.kind === "movie" ? "movie" : "episode";
  const cells = p.kind === "tv" ? p.cells : undefined;

  const submit = useCallback(async (releases: typeof picksToGrab, force = false) => {
    const ids = new Set(releases.flatMap((r) => "release" in r ? r.fills : manualPick(r, p.wanted, p.kind).fills));
    setSubmitting(true);
    try {
      if (await p.confirmReplacements([...ids])) await grabber.grabAll(releases, { watchFirst: p.watchFirst, force });
    } finally {
      setSubmitting(false);
    }
  }, [p, grabber]);
  const force = useCallback((r: Release) => submit([r], true), [submit]);
  const { action, handlers } = useGetPress({
    hidden,
    run: () => {
      if (!hidden) return submit(picksToGrab);
      clearFilters();
      if (selected.some((r) => r.rejected)) setShowRejected(true);
    },
    count: selected.length,
    size: selected.reduce((n, r) => n + r.size, 0),
  });

  const toggleSort = (key: SortKey) =>
    setSort((s) => (s.key === key ? { key, dir: s.dir === 1 ? -1 : 1 } : { key, dir: key === "age" ? 1 : -1 }));

  const cols = cells?.length ? "grid-cols-[16px_minmax(64px,auto)_minmax(240px,1fr)_auto_72px_64px_120px_48px]" : "grid-cols-[16px_minmax(240px,1fr)_auto_72px_64px_120px_48px]";

  return (
    <Sheet open={p.open} onOpenChange={p.onOpenChange}>
      <SheetContent className="w-full gap-0 overflow-hidden p-0 sm:max-w-[1180px]">
        <div className="flex flex-wrap items-center justify-between gap-x-6 gap-y-2 pt-6 pr-16 pb-4 pl-6">
          <div className="flex min-w-0 items-baseline gap-3 pr-8">
            <span className="label-caps">Releases</span>
            <SheetTitle className="truncate text-[14px] font-normal">{p.title}</SheetTitle>
            <SheetDescription className="truncate font-mono text-[12px]">{p.detail ?? ""}</SheetDescription>
          </div>
          <div className="flex items-center gap-2 font-mono text-[12px] text-muted-foreground tabular">
            {!state.done && !state.errored && <Spinner />}
            <span>
              {answered}/{live.length || "…"} indexers
            </span>
            {failed.length > 0 && (
              <span className="text-bad" title={failed.map((i) => `${i.name}: ${i.errors[0]}`).join("\n")}>
                · {failed.length} failed
              </span>
            )}
          </div>
        </div>

        {state.error && (
          <Notice tone="bad" className="mx-6 mb-3">
            {state.error}
          </Notice>
        )}

        <div className="flex flex-wrap items-center gap-x-1 gap-y-2 px-6 pb-3">
          {(facets.res.length > 1 || res.size > 0) && (
            <Group label="Res">
              {facets.res.map((r) => (
                <Chip
                  key={r}
                  on={res.has(r)}
                  onClick={() =>
                    setRes((s) => {
                      const n = new Set(s);
                      if (n.has(r)) n.delete(r);
                      else n.add(r);
                      return n;
                    })
                  }
                >
                  {resName(r)}
                </Chip>
              ))}
            </Group>
          )}
          <Group label="Audio">
            <Chip on={audio === "any"} onClick={() => setAudio("any")}>
              Any
            </Chip>
            <Chip on={audio === "en"} onClick={() => setAudio("en")}>
              EN
            </Chip>
            <Chip on={audio === "multi"} onClick={() => setAudio("multi")}>
              Multi
            </Chip>
            {facets.langs
              .filter((l) => l !== "English")
              .map((l) => (
                <Chip key={l} on={audio === `lang:${l}`} onClick={() => setAudio(`lang:${l}`)}>
                  {langCode(l)}
                </Chip>
              ))}
          </Group>
          <Group label="Subs">
            <Chip on={subs === "any"} onClick={() => setSubs("any")}>
              Any
            </Chip>
            <Chip on={subs === "en"} onClick={() => setSubs("en")}>
              EN
            </Chip>
            <Chip on={subs === "tagged"} onClick={() => setSubs("tagged")}>
              Tagged
            </Chip>
            <Chip on={subs === "none"} onClick={() => setSubs("none")}>
              None
            </Chip>
          </Group>
          {p.kind === "tv" && (
            <Group label="Shape">
              <Chip on={shape === "all"} onClick={() => setShape("all")}>
                All
              </Chip>
              <Chip on={shape === "packs"} onClick={() => setShape("packs")}>
                Packs
              </Chip>
              <Chip on={shape === "singles"} onClick={() => setShape("singles")}>
                Singles
              </Chip>
            </Group>
          )}
          {rejectedCount > 0 && (
            <label className="ml-auto inline-flex h-8 cursor-pointer items-center gap-2 text-[13px] text-muted-foreground select-none">
              <Checkbox checked={showRejected} onCheckedChange={(v) => setShowRejected(v === true)} />
              Show rejected
            </label>
          )}
        </div>

        <div className="min-h-0 flex-1 overflow-auto px-6 pb-4">
          <div className={cn("hidden h-8 items-center gap-x-4 border-b md:grid", cols)}>
            <span />
            {!!cells?.length && <span className="meta">covers {p.cellsLabel}</span>}
            <Th sort={sort} k="best" onClick={toggleSort}>
              release
            </Th>
            <Th sort={sort} k="res" onClick={toggleSort}>
              format
            </Th>
            <Th sort={sort} k="size" onClick={toggleSort} right>
              size
            </Th>
            <Th sort={sort} k="seeders" onClick={toggleSort} right>
              seeders
            </Th>
            <Th>indexer</Th>
            <Th sort={sort} k="age" onClick={toggleSort} right>
              age
            </Th>
          </div>

          {list.length === 0 && <div className="py-12 text-center text-[13px] text-muted-foreground">{state.done ? (plan.all.length ? "No releases match." : "Nothing found.") : state.errored ? "The search did not finish." : "Waiting for indexers…"}</div>}

          {list.slice(0, limit).map((r) => (
            <Row
              key={r.key}
              r={r}
              p={p}
              want={want}
              cols={cols}
              cells={cells}
              fills={picks.get(r.key)}
              bestScore={bestScore}
              open={expanded === r.key}
              onExpand={setExpanded}
              chosen={chosen.has(r.key)}
              onChoose={choose}
              busy={grabber.busy.has(r.key)}
              onForce={busy ? undefined : force}
              result={grabber.results.get(r.key)}
            />
          ))}
          {list.length > limit && (
            <div className="py-3 text-center">
              <Button variant="outline" size="sm" onClick={() => setLimit(limit + 100)}>
                Show {Math.min(100, list.length - limit)} more
              </Button>
            </div>
          )}
        </div>

        <div className="flex flex-wrap items-center justify-end gap-4 border-t px-6 py-4">
          {manual && (
            <p className="mr-auto text-[13px] text-muted-foreground">Closing keeps your picks here. Get on the title page chooses automatically.</p>
          )}
          {!manual && missing.length > 0 && state.done && (
            <span className="meta mr-auto">
              {missing.length === 1 ? (missingLabel?.(missing[0]) ?? `1 ${unit}`) : `${missing.length} ${unit}s`} not available yet
            </span>
          )}
          {action.hidden > 0 ? (
            <Button size="lg" {...handlers}>
              Show {plural(action.hidden, "hidden pick")}
            </Button>
          ) : (
            <Button size="lg" className="min-w-[240px] justify-between" disabled={action.count === 0 || busy} {...handlers}>
              <span className="flex items-center gap-2">
                {busy && <Spinner className="size-4" />}
                {action.count === 0 ? "Select releases" : `Get ${plural(action.count, "release")}`}
              </span>
              {!busy && action.size > 0 && <span className="font-mono text-[12px] tabular">{bytes(action.size)}</span>}
            </Button>
          )}
        </div>
      </SheetContent>
    </Sheet>
  );
}

function Group({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="mr-4 inline-flex items-center gap-1">
      <span className="meta mr-1">{label}</span>
      {children}
    </div>
  );
}

function Chip({ on, onClick, children }: { on: boolean; onClick: () => void; children: ReactNode }) {
  return (
    <button
      type="button"
      aria-pressed={on}
      onClick={onClick}
      className={cn(
        "h-8 cursor-pointer rounded-[2px] px-2 font-mono text-[12px] text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/60",
        on && "bg-accent text-foreground",
      )}
    >
      {children}
    </button>
  );
}

function Th({
  children,
  sort,
  k,
  onClick,
  right,
}: {
  children: ReactNode;
  sort?: { key: SortKey; dir: 1 | -1 };
  k?: SortKey;
  onClick?: (k: SortKey) => void;
  right?: boolean;
}) {
  const active = sort && k && sort.key === k;
  if (!k || !onClick) return <span className={cn("meta", right && "text-right")}>{children}</span>;
  return (
    <button
      type="button"
      onClick={() => onClick(k)}
      className={cn("meta inline-flex cursor-pointer items-center gap-1 outline-none hover:text-foreground focus-visible:underline", right && "justify-end", active && "text-foreground")}
    >
      {children}
      {active && (sort.dir === -1 ? <ArrowDown className="size-3" /> : <ArrowUp className="size-3" />)}
    </button>
  );
}

/** "S01 pack", "S01–S03", "E05", "3 eps", or the movie title in a collection. */
function coverLabel(r: Release, p: ReleaseSheetProps): string {
  if (p.kind === "movie") return p.movieLabel && r.movieTmdb && p.wanted.length > 1 ? p.movieLabel(r.movieTmdb) : "";
  const n = r.covers?.length ?? 0;
  const countLabel = n ? ` ${plural(n, "ep")}` : "";
  const i = r.info;
  switch (r.kind) {
    case "complete":
      return `All${countLabel}`;
    case "multi-season":
      return `S${String(i.seasons?.[0]).padStart(2, "0")}–S${String(i.seasons?.[i.seasons.length - 1]).padStart(2, "0")}${countLabel}`;
    case "season":
      return `S${String(i.seasons?.[0] ?? "").padStart(2, "0")} pack${countLabel}`;
    case "multi": {
      const count = n || i.episodes?.length || i.absolute?.length;
      return count ? plural(count, "ep") : "Multiple episodes";
    }
    default:
      if (i.seasons?.length && i.episodes?.length) return epCode(i.seasons[0], i.episodes[0]);
      if (i.absolute?.length) return `#${i.absolute[0]}`;
      return "";
  }
}

function LangSpecs({ r }: { r: Release }) {
  const l = langsOf(r.info);
  if (!l.audioTagged) return <Spec dim title="No language in the name; usually the original audio">EN?</Spec>;
  return (
    <>
      {l.audio.map((a) => (
        <Spec key={a} title={a}>
          {langCode(a)}
        </Spec>
      ))}
    </>
  );
}

function SubSpecs({ r }: { r: Release }) {
  const l = langsOf(r.info);
  if (l.hardsub)
    return (
      <Spec tone="bad" title="Burnt-in subtitles">
        hard
      </Spec>
    );
  if (l.subs.length)
    return (
      <>
        {l.subs.map((s) => (
          <Spec key={s} title={s}>
            {langCode(s)}
          </Spec>
        ))}
      </>
    );
  if (l.subbed) return <Spec title="Subtitles mentioned, language unknown">subs</Spec>;
  return <span className="meta">–</span>;
}

const Row = memo(function Row({
  r,
  p,
  want,
  cols,
  cells = [],
  fills,
  bestScore,
  open,
  onExpand,
  chosen,
  onChoose,
  busy,
  onForce,
  result,
}: {
  r: Release;
  p: ReleaseSheetProps;
  want: Set<number>;
  cols: string;
  cells?: { id: number; tone: Tone }[];
  fills?: number[];
  bestScore: number;
  open: boolean;
  onExpand: (key: string | null) => void;
  chosen: boolean;
  onChoose: (key: string, on: boolean) => void;
  busy: boolean;
  onForce?: (r: Release) => void;
  result?: GrabResult;
}) {
  const onToggle = () => onExpand(open ? null : r.key);
  const i = r.info;
  const picked = !!fills;
  const nFills = (r.covers ?? []).filter((id) => want.has(id)).length;
  const extras = (r.covers?.length ?? 0) - nFills;
  const cover = coverLabel(r, p);
  const coverage = cells.length > 0 && <Covers ids={r.covers} cells={cells} />;
  const tags = [resName(i.resolution), i.source, codecName(i.codec), i.hdr, i.tenBit && "10bit"].filter(Boolean) as string[];
  const audioBits = [i.audio, i.channels].filter(Boolean).join(" ");
  const sent = result?.ok;
  const failed = result && !result.ok;

  const why = r.rejected ? (
    <span className="text-bad">Rejected: {(r.reasons ?? []).join(", ")}</span>
  ) : picked ? (
    <span className="text-foreground">
      roarr's pick, score {Math.round(r.score)}
      {p.kind === "tv" && fills ? `, fills ${fills.length} of ${p.wanted.length}` : ""}
    </span>
  ) : bestScore ? (
    <span className="text-muted-foreground">
      Score {Math.round(r.score)}, the pick has {Math.round(bestScore)}
      {p.kind === "tv" && extras > 0 ? `. Also ${extras} episodes you did not select` : ""}
    </span>
  ) : (
    <span className="text-muted-foreground">Score {Math.round(r.score)}</span>
  );

  const box = result?.unconfirmed ? (
    <CircleHelp className="size-4 text-miss" aria-label="Check Downloads to confirm" />
  ) : sent ? (
    <Check className="size-4 text-have" aria-label="Sent to the download client" />
  ) : busy ? (
    <Spinner label="Sending to the download client" />
  ) : (
    <Checkbox checked={chosen} onCheckedChange={(v) => onChoose(r.key, v === true)} onClick={(e) => e.stopPropagation()} aria-label={`Select ${r.title}`} />
  );

  return (
    <div className={cn("border-b", r.rejected && "opacity-60")}>
      {/* Desktop: one grid row. */}
      <div
        className={cn("hidden min-h-9 cursor-pointer items-center gap-x-4 py-1 outline-none hover:bg-card md:grid", cols, (open || chosen) && "bg-card")}
        role="button"
        tabIndex={0}
        aria-expanded={open}
        onClick={onToggle}
        onKeyDown={(e) => {
          // Keys pressed on the checkbox inside the row are the checkbox's.
          if (e.target !== e.currentTarget) return;
          if (e.key === "Enter") {
            e.preventDefault();
            onToggle();
          } else if (e.key === " ") {
            e.preventDefault();
            onChoose(r.key, !chosen);
          }
        }}
      >
        <span className="grid place-items-center">{box}</span>
        {coverage}
        <span className="min-w-0 truncate font-mono text-[12px]" title={r.title}>
          {r.title}
        </span>
        <span className="flex flex-wrap gap-1">
          {tags.map((v) => (
            <Spec key={v} tone={r.rejected && /CAM|TS|TC/i.test(v) ? "bad" : undefined}>
              {v}
            </Spec>
          ))}
          <LangSpecs r={r} />
        </span>
        <span className="text-right font-mono text-[12px] tabular">{bytes(r.size)}</span>
        <span className={cn("text-right font-mono text-[12px] tabular", r.seeders === 0 && "text-bad")}>{r.seeders}</span>
        <span className="truncate text-[13px] text-muted-foreground">{r.indexers.length > 1 ? `${r.indexers.length} indexers` : r.indexer}</span>
        <span className="text-right font-mono text-[12px] text-muted-foreground tabular">{age(r.ageHours)}</span>
      </div>

      {/* Phone: stacked card. */}
      <div className="flex items-start gap-3 py-3 md:hidden">
        <span className="pt-1">{box}</span>
        <button className="min-w-0 flex-1 cursor-pointer text-left outline-none focus-visible:underline" aria-expanded={open} onClick={onToggle}>
          <span className="block font-mono text-[12px] leading-5 break-all">{r.title}</span>
          {coverage}
          <span className="mt-2 flex flex-wrap gap-1">
            {cover && <Spec>{cover}</Spec>}
            {tags.map((v) => (
              <Spec key={v}>{v}</Spec>
            ))}
            <LangSpecs r={r} />
          </span>
          <span className="mt-2 flex flex-wrap gap-x-3 font-mono text-[12px] text-muted-foreground tabular">
            <span>{bytes(r.size)}</span>
            <span className={cn(r.seeders === 0 && "text-bad")}>{r.seeders} seeders</span>
            <span>{age(r.ageHours)}</span>
          </span>
        </button>
      </div>

      {open && (
        <div className="mb-2 flex flex-wrap items-center gap-x-4 gap-y-2 rounded-[2px] bg-card px-4 py-3 text-[13px] md:ml-8">
          <span className="mr-auto">
            {why}
            {p.kind === "tv" && !picked && !r.rejected && nFills > 0 && <span className="text-muted-foreground">, fills {nFills}</span>}
          </span>
          <span className="flex basis-full flex-wrap gap-x-4 gap-y-1 font-mono text-[12px] text-muted-foreground">
            {cover && <span>{cover}</span>}
            {audioBits && <span>{audioBits}</span>}
            {i.group && <span>{i.group}</span>}
            {(i.repack || i.proper) && <span>{i.repack ? "repack" : "proper"}</span>}
            <span className="inline-flex gap-1">
              <SubSpecs r={r} />
            </span>
          </span>
          {r.notes && r.notes.length > 0 && (
            <span className="flex basis-full flex-wrap gap-1">
              {r.notes.map((n) => (
                <Spec key={n} dim>
                  {n}
                </Spec>
              ))}
            </span>
          )}
          {r.infoUrl && (
            <Button asChild variant="ghost" size="sm">
              <a href={r.infoUrl} target="_blank" rel="noreferrer noopener">
                <ExternalLink /> Indexer page
              </a>
            </Button>
          )}
        </div>
      )}
      {failed && (
        <div className="mb-2 flex flex-wrap items-center gap-2 rounded-[2px] bg-card px-4 py-3 text-[13px] md:ml-8">
          <span className="text-bad">
            {result.message}
            {result.rejections?.length ? `: ${result.rejections.join(", ")}` : ""}
          </span>
          {result.canForce && (
            <Button variant="outline" size="sm" className="text-destructive" disabled={!onForce} onClick={() => onForce?.(r)}>
              Download anyway
            </Button>
          )}
        </div>
      )}
    </div>
  );
});
