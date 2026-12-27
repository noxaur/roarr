import { useEffect, useRef, useState, type ReactNode } from "react";
import { ArrowLeft } from "lucide-react";
import { toast } from "sonner";
import { api, type Kind, type MovieDetail, type SeriesDetail, type TitleLanguages } from "@/lib/api";
import { peek } from "@/lib/cache";
import { errText } from "@/lib/actions";
import { bytes } from "@/lib/format";
import { updateTitleLanguages } from "@/lib/prefetch";
import { searchAdvice } from "@/lib/recovery";
import type { useSearch } from "@/lib/useSearch";
import type { LivePlan } from "@/lib/releases";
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
  const timer = useRef(0);
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);
  return (id?: number, tmdb?: number) => {
    reloadActivity();
    clearTimeout(timer.current);
    timer.current = window.setTimeout(() => {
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
  year,
  meta,
  state,
  actions,
}: {
  poster?: string;
  title: string;
  year?: number;
  meta: (string | number | null | undefined | false)[];
  state?: ReactNode;
  actions?: ReactNode;
}) {
  return (
    <div className="flex gap-6">
      <div className="aspect-[2/3] w-16 shrink-0 overflow-hidden rounded-[2px] bg-muted sm:w-[84px]">
        <PosterImg src={poster} title={title} year={year} />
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
  busy,
  disabled,
  plan,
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
  onGet: () => void;
  busy: boolean;
  disabled: boolean;
  plan: LivePlan;
  wantedCount: number;
  search: ReturnType<typeof useSearch>;
  units: string;
  onMonitor?: () => void;
  onChoose: () => void;
  chooseLabel?: string;
  /** The title's language pickers (useTitleLanguages). */
  languages?: { audio: ReactNode; subtitles: ReactNode };
}) {
  const advice = disabled ? undefined : searchAdvice(search, plan);
  const get = { label: cta, run: onGet };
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
    case "partial":
      primary = { label: `Get ${wantedCount - plan.missing.length} of ${wantedCount} ${units}`, run: onGet };
      break;
    case "empty":
      if (onMonitor) {
        primary = { label: "Monitor for new releases", run: onMonitor };
        secondary = get;
      }
  }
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

      {languages && (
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
      )}

      {advice && (
        <p role="status" className="mb-3 text-[13px] text-muted-foreground">
          {advice.message}
        </p>
      )}
      <Button size="lg" className="w-full justify-between" disabled={disabled || busy || search.retrying} onClick={primary.run}>
        <span className="flex min-w-0 items-center gap-2 truncate">
          {(busy || search.retrying) && <Spinner className="size-4" />}
          {search.retrying ? "Retrying search…" : primary.label}
        </span>
        {primary.run === onGet && plan.picks.length > 0 && plan.size > 0 && <span className="font-mono text-[12px] tabular">{bytes(plan.size)}</span>}
      </Button>
      <Button variant="outline" className="mt-2 w-full justify-start" onClick={secondary.run} disabled={wantedCount === 0 || busy}>
        {secondary.label}
      </Button>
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
            <TitleHead poster={known.poster} title={known.title} year={known.year} meta={[known.year]} />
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
