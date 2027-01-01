import { useEffect, useRef, useState, type KeyboardEvent, type PointerEvent as ReactPointerEvent, type ReactNode } from "react";
import { ArrowLeft } from "lucide-react";
import { toast } from "sonner";
import { api, type Kind, type MovieDetail, type SeriesDetail, type TitleLanguages } from "@/lib/api";
import { forgetTitles, peek } from "@/lib/cache";
import { errText } from "@/lib/actions";
import { bytes } from "@/lib/format";
import { updateTitleLanguages } from "@/lib/prefetch";
import { searchAdvice } from "@/lib/recovery";
import type { useSearch } from "@/lib/useSearch";
import type { Grabber, LivePlan } from "@/lib/releases";
import { libraryHref } from "@/lib/rank";
import { Link, useRouter } from "@/lib/router";
import { useStore } from "@/lib/store";
import { cn } from "@/lib/utils";
import { Button } from "@/components/ui/button";
import { RadioGroup, RadioGroupItem } from "@/components/ui/radio-group";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "./kit";
import { LanguagePicker } from "./LanguagePicker";
import { PosterImg } from "./Poster";

export function useTitleDetail<T>(key: string, load: (fresh: boolean) => Promise<T>) {
  const [detail, setDetail] = useState(() => peek<T>(key));
  const [error, setError] = useState("");
  const request = useRef(0);
  const read = (fresh: boolean) => {
    const id = ++request.current;
    load(fresh).then(
      (next) => {
        if (id === request.current) setDetail(next);
      },
      (e) => {
        if (id === request.current && !detail) setError(errText(e));
      },
    );
  };
  // The router mounts a separate page for each title.
  useEffect(() => { read(false); }, []);
  return { detail, error, reload: () => read(true) };
}

export function useAfterGrab(d: MovieDetail | SeriesDetail, reload: () => void) {
  const { reloadActivity, reloadLibrary } = useStore();
  const { navigate } = useRouter();
  const activityTimer = useRef(0);
  const detailTimer = useRef(0);
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);
  return (id?: number, tmdb?: number, hasSent = false) => {
    const inBurst = hasSent && activityTimer.current !== 0;
    if (inBurst) forgetTitles();
    else reloadActivity();
    clearTimeout(activityTimer.current);
    activityTimer.current = window.setTimeout(() => {
      activityTimer.current = 0;
      // Titles prefetched since the last grab are still fresh.
      if (inBurst) api.refreshActivity().catch(() => {});
    }, 250);

    clearTimeout(detailTimer.current);
    detailTimer.current = window.setTimeout(() => {
      const added = !d.inLibrary && id && (d.kind === "tv" || tmdb === d.tmdbId);
      if (d.kind === "movie" || added) reloadLibrary();
      if (!mounted.current) return;
      if (added) navigate(libraryHref({ kind: d.kind, id }), { replace: true });
      else reload();
    }, 1200);
  };
}

/** Head | sticky "get" panel; body below the head. On phones the panel follows the head. */
export function TitleLayout({ head, aside, body }: { head: ReactNode; aside: ReactNode; body: ReactNode }) {
  return (
    <div className="grid items-start gap-x-8 gap-y-8 [grid-template-areas:'head'_'aside'_'body'] lg:grid-cols-[minmax(0,1fr)_320px] lg:[grid-template-areas:'head_aside'_'body_aside']">
      <div className="min-w-0 [grid-area:head]">{head}</div>
      <aside className="self-start [grid-area:aside] lg:sticky lg:top-12">{aside}</aside>
      <div className="min-w-0 [grid-area:body]">{body}</div>
    </div>
  );
}

export function Crumbs({ section }: { section: "Shows" | "Movies" }) {
  return (
    <nav className="mb-6 flex items-center gap-2 text-[13px] text-muted-foreground">
      <Link to={section === "Shows" ? "/shows" : "/movies"} className="inline-flex items-center gap-2 rounded-[2px] outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/60">
        <ArrowLeft className="size-4" /> Library
      </Link>
      <span>/</span>
      <span>{section}</span>
    </nav>
  );
}

/** Poster thumb for identification, title, and one line of facts in mono. */
export function TitleHead({
  poster,
  title,
  meta,
  state,
  actions,
}: {
  poster?: string;
  title: string;
  meta: (string | number | null | undefined | false)[];
  state?: ReactNode;
  actions?: ReactNode;
}) {
  return (
    <div className="flex gap-6">
      <div className="aspect-[2/3] w-16 shrink-0 overflow-hidden rounded-[2px] bg-muted sm:w-[84px]">
        <PosterImg src={poster} title={title} />
      </div>
      <div className="min-w-0 flex-1 pt-1">
        <div className="flex items-start gap-4">
          <h1 className="min-w-0 flex-1 text-[clamp(1.5rem,3vw,2.25rem)] leading-[1.1] font-medium text-balance">{title}</h1>
          {actions && <div className="flex shrink-0 items-center gap-2">{actions}</div>}
        </div>
        <p className="mt-2 flex flex-wrap gap-x-2 font-mono text-[12px] text-muted-foreground">
          {meta.filter(Boolean).map((m, i) => (
            <span key={i} className="whitespace-nowrap">
              {i > 0 && <span className="mr-2 opacity-60">·</span>}
              {m}
            </span>
          ))}
        </p>
        {state && <div className="mt-3 flex flex-wrap items-center gap-x-4 gap-y-2">{state}</div>}
      </div>
    </div>
  );
}

export interface GetOption {
  value: string;
  label: string;
  disabled?: boolean;
}

export function useGot(units: "episodes" | "movies") {
  const [got, setGot] = useState<{ key: string; label: string; ids: number[] }>();
  useEffect(() => {
    if (!got) return;
    const timer = window.setTimeout(() => setGot(undefined), 2000);
    return () => clearTimeout(timer);
  }, [got]);

  const markGot = (wanted: number[], what: string, confirmed: number[] | number) => {
    const count = typeof confirmed === "number" ? confirmed : confirmed.length;
    const full = count === wanted.length;
    // Auto reports a count, so a partial reply can't identify which cells to light.
    const ids = typeof confirmed !== "number" ? confirmed : full ? wanted : [];
    setGot({ key: wanted.join(","), label: full ? `Got ${what}` : `Got ${count} of ${wanted.length} ${units}`, ids });
  };
  return { got, markGot };
}

// Results can settle between pointer down (or Space) and the native click.
export function useGetPress<T extends { run: () => void }>(current: T) {
  const [held, setHeld] = useState<{ action: T; button: HTMLElement }>();
  const action = held?.action ?? current;
  const cancel = () => setHeld(undefined);
  useEffect(() => {
    if (!held) return;
    const release = (e: PointerEvent) => {
      if (!e.composedPath().includes(held.button)) cancel();
    };
    window.addEventListener("pointerup", release, true);
    return () => window.removeEventListener("pointerup", release, true);
  }, [held]);
  return {
    action,
    handlers: {
      onPointerDown: (e: ReactPointerEvent<HTMLButtonElement>) => {
        if (e.button === 0) setHeld({ action: current, button: e.currentTarget });
      },
      onPointerCancel: cancel,
      onBlur: cancel,
      onKeyDown: (e: KeyboardEvent<HTMLButtonElement>) => {
        if (e.key === " " && !e.repeat) setHeld({ action: current, button: e.currentTarget });
      },
      onClick: () => {
        cancel();
        action.run();
      },
    },
  };
}

/**
 * The one question every title page asks: what do you want? Picking an
 * option re-scopes the search; the button grabs roarr's best pick for it.
 * The card holds only the action. The reason for the pick is one click away,
 * in "Pick releases manually".
 */
export function GetCard({
  options,
  value,
  onValueChange,
  cta,
  onGet,
  grabber,
  confirmation,
  plan,
  queuedCount,
  wantedCount,
  search,
  units,
  onMonitor,
  onChoose,
  chooseLabel = "Pick releases manually",
  languages,
}: {
  options: GetOption[];
  value: string;
  onValueChange: (v: string) => void;
  cta: string;
  onGet: (pending: number[] | null) => Promise<void>;
  grabber: Grabber;
  confirmation?: string;
  plan: LivePlan;
  queuedCount: number;
  wantedCount: number;
  search: ReturnType<typeof useSearch>;
  units: string;
  onMonitor?: () => void;
  onChoose: () => void;
  chooseLabel?: string;
  /** The title's language pickers (useTitleLanguages). */
  languages: { audio: ReactNode; subtitles: ReactNode };
}) {
  const [submitting, setSubmitting] = useState("");
  const busy = !!submitting || grabber.busy.size > 0;
  const disabled = wantedCount === 0;
  // Price and confirm only pending fills. The grabber needs the whole plan to keep retries disjoint.
  const picks = search.done && plan.picks.length ? grabber.pendingPicks : null;
  const uncertain = picks && (picks.length ? picks : plan.picks).some((p) => grabber.results.get(p.release.key)?.unconfirmed);
  const count = uncertain ? 0 : picks?.reduce((n, p) => n + p.fills.length, 0) ?? wantedCount;
  const advice = !count || busy || confirmation ? undefined : searchAdvice(search, plan);
  let label = cta;
  if (disabled && queuedCount) label = "Already downloading";
  else if (uncertain) label = "Check Downloads to confirm";
  else if (!count && picks) label = "Already sent";
  else if (count < wantedCount) label = `Get ${count} of ${wantedCount} ${units}`;
  const submit = async () => {
    setSubmitting(label);
    try {
      await onGet(picks ? picks.flatMap((p) => p.fills) : null);
    } finally {
      setSubmitting("");
    }
  };
  const get: { label: string; run: () => void } = { label, run: submit };
  const choose = { label: chooseLabel, run: onChoose };
  let primary = get;
  let secondary = choose;
  switch (advice?.action) {
    case "retry":
      primary = { label: "Retry search", run: search.retry };
      break;
    case "review":
      primary = { label: "Review rejected releases", run: onChoose };
      secondary = get;
      break;
    case "choose":
      primary = choose;
      secondary = get;
      break;
    case "empty":
      if (onMonitor) {
        primary = { label: "Monitor for new releases", run: onMonitor };
        secondary = get;
      }
  }
  const { action, handlers } = useGetPress({
    ...primary,
    size: primary === get && count && picks ? picks.reduce((n, p) => n + p.release.size, 0) : 0,
    message: advice?.message,
  });
  return (
    <div className="rounded-[2px] bg-card p-4">
      {options.length > 1 && (
        <RadioGroup value={value} onValueChange={onValueChange} className="mb-4 gap-1">
          {options.map((o) => (
            <label
              key={o.value}
              className={cn(
                "flex h-9 cursor-pointer items-center gap-3 rounded-[2px] px-3 text-[14px] hover:bg-accent/60 has-[[data-state=checked]]:bg-accent",
                o.disabled && "pointer-events-none opacity-40",
              )}
            >
              <RadioGroupItem value={o.value} disabled={o.disabled} />
              {o.label}
            </label>
          ))}
        </RadioGroup>
      )}

      <div className="mb-3 space-y-2 text-[13px] text-muted-foreground">
        <div className="flex items-center justify-between gap-3">
          Audio
          {languages.audio}
        </div>
        <div className="flex items-center justify-between gap-3">
          Subtitles
          {languages.subtitles}
        </div>
      </div>

      <Button size="lg" className="w-full justify-between" disabled={!count || busy || !!confirmation || search.retrying} {...handlers}>
        <span className="flex min-w-0 items-center gap-2 truncate">
          {(busy || search.retrying) && <Spinner className="size-4" />}
          {confirmation || submitting || (search.retrying ? "Retrying search…" : action.label)}
        </span>
        {!busy && !confirmation && !search.retrying && action.size > 0 && <span className="font-mono text-[12px] tabular">{bytes(action.size)}</span>}
      </Button>
      <Button variant="outline" className="mt-2 w-full justify-start" onClick={secondary.run} disabled={disabled || busy}>
        {secondary.label}
      </Button>
      {action.message && <p role="status" className="mt-3 text-[13px] text-muted-foreground">{action.message}</p>}
      {queuedCount > 0 && !disabled && <p className="mt-3 text-[13px] text-muted-foreground">Skipping {queuedCount} already downloading.</p>}
    </div>
  );
}

/**
 * The audio and subtitle languages one title is grabbed and verified in. A
 * change is saved on the server, which scores the next search with it, so
 * `key` changes with it to start the search over.
 */
export function useTitleLanguages(kind: Kind, id: number | undefined, d: TitleLanguages) {
  const pick = (x: TitleLanguages): TitleLanguages => ({ audioLanguages: x.audioLanguages, customAudio: x.customAudio, subtitleLanguages: x.subtitleLanguages, customSubtitles: x.customSubtitles });
  const [st, setSt] = useState(() => pick(d));
  const from = JSON.stringify(pick(d));
  // eslint-disable-next-line react-hooks/exhaustive-deps
  useEffect(() => setSt(pick(d)), [from]);
  const save = (which: "audio" | "subtitles") => async (languages: string[] | null) => {
    if (!id) return;
    try {
      const saved = await api.setLanguages(kind, id, which, languages);
      updateTitleLanguages(kind, id, saved);
      setSt(saved);
    } catch (e) {
      toast.error(errText(e));
    }
  };
  return {
    key: `${(st.audioLanguages ?? []).join(",")}/${(st.subtitleLanguages ?? []).join(",")}`,
    audio: <LanguagePicker value={st.audioLanguages} onChange={save("audio")} onReset={st.customAudio ? () => save("audio")(null) : undefined} disabled={!id} className="w-40" />,
    subtitles: (
      <LanguagePicker value={st.subtitleLanguages} onChange={save("subtitles")} onReset={st.customSubtitles ? () => save("subtitles")(null) : undefined} emptyLabel="None needed" disabled={!id} className="w-40" />
    ),
  };
}

/**
 * What a title page shows while its details load. The library already knows
 * the poster and the name, so they appear at once, in the place the page puts
 * them; only the parts that wait on Sonarr or Radarr are placeholders.
 */
export function TitleSkeleton({ section, known }: { section: "Shows" | "Movies"; known?: { poster?: string; title: string; year?: number } }) {
  return (
    <>
      <Crumbs section={section} />
      <TitleLayout
        head={
          known ? (
            <TitleHead poster={known.poster} title={known.title} meta={[known.year]} />
          ) : (
            <div className="flex gap-6">
              <Skeleton className="aspect-[2/3] w-16 shrink-0 sm:w-[84px]" />
              <div className="flex-1 space-y-3 pt-1">
                <Skeleton className="h-8 w-2/3" />
                <Skeleton className="h-3 w-1/3" />
              </div>
            </div>
          )
        }
        aside={<Skeleton className="h-[248px]" />}
        body={null}
      />
    </>
  );
}
