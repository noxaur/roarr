import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { api, type AlbumDetail, type ArtistDetail, type CreatorKind, type Release } from "@/lib/api";
import { autoGet } from "@/lib/actions";
import { bytes } from "@/lib/format";
import { useGrabber, useLivePlan, type GrabOpts } from "@/lib/releases";
import { useRouter } from "@/lib/router";
import { useStore } from "@/lib/store";
import { peek } from "@/lib/cache";
import { keys, loadArtist, loadArtistByMbid } from "@/lib/prefetch";
import { useSearch } from "@/lib/useSearch";
import { cn } from "@/lib/utils";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Dot, Notice, SectionHead, Spec, State, type Tone } from "@/components/kit";
import { ManageMenu } from "@/components/Manage";
import { PosterImg } from "@/components/Poster";
import { ReleaseSheet } from "@/components/ReleaseSheet";
import { Crumbs, GetCard, TitleHead, TitleLayout, TitleSkeleton, type GetOption } from "@/components/Title";

// An artist's page (music) or an author's (audiobooks): the same page, as
// an album and a book are the same to roarr. Only the words differ.
const WORDS = {
  music: {
    section: "Music",
    one: "album",
    many: "albums",
    every: "Every studio album",
    list: "Albums",
    none: "No albums or EPs are listed for this artist.",
    others: "live albums, compilations, remixes",
    count: (n: number) => `${n} albums and EPs`,
  },
  audiobook: {
    section: "Audiobooks",
    one: "book",
    many: "books",
    every: "Every book",
    list: "Books",
    none: "Audible lists no books by this author in your languages.",
    others: "written with others, abridged, collections",
    count: (n: number) => `${n} books`,
  },
} as const;

export function CreatorPage({ kind, id, mbid }: { kind: CreatorKind; id?: number; mbid?: string }) {
  const { library } = useStore();
  const key = id ? keys.artist(kind, id) : keys.artistMbid(kind, mbid ?? "");
  // A hover on the link usually filled the cache already.
  const [d, setD] = useState<ArtistDetail | null>(() => peek<ArtistDetail>(key) ?? null);
  const [error, setError] = useState<string | null>(null);
  const shown = useRef(!!d);
  const load = useCallback(
    (fresh = false) =>
      (id ? loadArtist(kind, id, fresh) : loadArtistByMbid(kind, mbid ?? "", fresh))
        .then((x) => {
          shown.current = true;
          setD(x);
        })
        // A failed refresh keeps the page that is on screen.
        .catch((e) => !shown.current && setError(String(e.message ?? e))),
    [kind, id, mbid],
  );
  useEffect(() => {
    load();
  }, [load]);
  if (error) return <Notice tone="bad">{error}</Notice>;
  if (!d) return <TitleSkeleton section={WORDS[kind].section} known={library.find((i) => i.kind === kind && (id ? i.id === id : i.mbid === mbid))} />;
  return <ArtistView kind={kind} d={d} reload={() => load(true)} />;
}

type Scope = "latest" | "missing" | "studio" | "custom";

const albumTone = (a: AlbumDetail): Tone => (a.hasFile ? "have" : a.queued ? "live" : a.wanted ? "miss" : "none");
const albumState = (kind: CreatorKind, a: AlbumDetail) => {
  const files = kind === "music" ? `${a.tracks} tracks` : `${a.tracks} ${a.tracks === 1 ? "file" : "files"}`;
  return a.hasFile ? (kind === "music" ? `${files} · ${bytes(a.size ?? 0)}` : bytes(a.size ?? 0)) : a.queued ? "downloading" : a.tracks ? `${files}, incomplete` : a.wanted ? "missing" : "";
};
/** "Live" for an album that is not a plain album; "Mistborn 2" for a book in a series. */
const albumTag = (a: AlbumDetail) => {
  const s = a.series?.find((x) => x.seq && /^\d+(\.\d+)?$/.test(x.seq)) ?? a.series?.[0];
  if (s) return s.seq ? `${s.name} ${s.seq}` : s.name;
  return a.type && a.type !== "Album" ? a.type : "";
};
/** "Read by Michael Kramer · 25 h" */
const bookLine = (a: AlbumDetail) =>
  [a.narrators?.length ? `Read by ${a.narrators.slice(0, 2).join(", ")}${a.narrators.length > 2 ? " and others" : ""}` : "", a.minutes ? `${Math.round(a.minutes / 60)} h` : ""]
    .filter(Boolean)
    .join(" · ");

function ArtistView({ kind, d, reload }: { kind: CreatorKind; d: ArtistDetail; reload: () => void }) {
  const w = WORDS[kind];
  const { reloadActivity, reloadLibrary } = useStore();
  const { navigate, search: params } = useRouter();
  const albums = d.albums;
  const byId = useMemo(() => new Map(albums.map((a) => [a.id, a])), [albums]);
  const latest = useMemo(() => [...albums].reverse().find((a) => a.studio && a.type !== "EP" && a.year) ?? albums[albums.length - 1], [albums]);
  const missing = albums.filter((a) => a.wanted && !a.hasFile && !a.queued).map((a) => a.id);
  const studio = albums.filter((a) => a.studio && !a.hasFile).map((a) => a.id);

  // The book a search found, when the page was opened from it.
  const found = useMemo(() => {
    const w = params.get("work")?.toLowerCase();
    return w ? albums.find((a) => a.title.toLowerCase() === w) : undefined;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);
  // What a returning visitor most likely wants first: the book searched for, what is missing, else the newest album or book.
  const [scope, setScope] = useState<Scope>(() => (found ? "custom" : missing.length ? "missing" : "latest"));
  const [ticked, setTicked] = useState<Set<number>>(() => new Set(found ? [found.id] : []));
  const [sheet, setSheet] = useState(params.get("pick") === "1");
  const [busy, setBusy] = useState(false);
  // The button confirms the grab for 2 s: "Got OK Computer".
  const [got, setGot] = useState<{ key: string; label: string } | null>(null);
  const gotTimer = useRef(0);
  useEffect(() => () => clearTimeout(gotTimer.current), []);

  const selArr = useMemo(() => {
    const ids = scope === "latest" ? (latest ? [latest.id] : []) : scope === "missing" ? missing : scope === "studio" ? studio : [...ticked];
    return ids.filter((x) => byId.has(x)).sort((a, b) => a - b);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [scope, ticked, latest?.id, missing.join(","), studio.join(","), byId]);
  const sel = useMemo(() => new Set(selArr), [selArr]);
  const selKey = selArr.join(",");
  const n = selArr.length;
  const what = n === 1 ? (byId.get(selArr[0])?.title ?? `1 ${w.one}`) : `${n} ${w.many}`;

  // One stream: the artist's or author's query brings every album,
  // discography, book and series pack; a few selected ones get queries of
  // their own.
  const streams = useMemo(() => {
    const s: Record<string, string> = d.inLibrary ? { kind, id: String(d.id) } : { kind, mbid: d.mbid ?? "" };
    if (n > 0 && n <= 3) s.albums = selKey;
    return [s];
  }, [kind, d.id, d.mbid, d.inLibrary, n, selKey]);
  const search = useSearch(`${kind}:${d.mbid}`, streams);
  const relevant = useCallback((r: Release) => (r.covers ?? []).some((c) => sel.has(c)), [sel]);
  const plan = useLivePlan(search, relevant, selArr, kind);

  const later = useRef(0);
  const after = (artistId?: number) => {
    reloadActivity();
    clearTimeout(later.current);
    later.current = window.setTimeout(() => {
      reloadLibrary();
      if (!d.inLibrary && artistId) navigate(`/${kind}/${artistId}`, { replace: true });
      else reload();
    }, 1200);
  };

  const recovery = { review: () => setSheet(true), retry: search.retry };
  const grabber = useGrabber(
    plan.all, selArr, kind,
    useCallback(
      async (r: Release, opts: GrabOpts) => {
        const covers = r.covers ?? [];
        const fills = opts.fills ?? [];
        const res = await api.grab({ kind, artistId: d.inLibrary ? d.id : 0, mbid: d.mbid, albumIds: fills.length ? fills : covers, release: r, force: opts.force });
        if (res.ok) after(res.artistId);
        return res;
      },
      // eslint-disable-next-line react-hooks/exhaustive-deps
      [d, sel],
    ),
    recovery.review,
  );

  const markGot = () => {
    setGot({ key: selKey, label: `Got ${what}` });
    clearTimeout(gotTimer.current);
    gotTimer.current = window.setTimeout(() => setGot(null), 2000);
  };

  const get = async () => {
    setBusy(true);
    try {
      if (search.done && plan.picks.length) {
        if ((await grabber.grabAll(plan.picks.map((x) => x.release))) && !plan.missing.length) markGot();
      } else {
        const res = await autoGet({ kind, artistId: d.inLibrary ? d.id : 0, mbid: d.mbid, albums: selArr }, what, recovery);
        if (res) {
          if (!res.missing?.length) markGot();
          after(res.grabs?.find((g) => g.result.ok)?.result.artistId);
        }
      }
    } finally {
      setBusy(false);
    }
  };

  const toggle = (id: number) => {
    const next = new Set(scope === "custom" ? ticked : sel);
    if (next.has(id)) next.delete(id);
    else next.add(id);
    setTicked(next);
    setScope("custom");
  };

  const options: GetOption[] = [
    ...(latest ? [{ value: "latest", label: `Latest: ${latest.title}` }] : []),
    ...(missing.length ? [{ value: "missing", label: `Missing ${w.many} (${missing.length})` }] : []),
    { value: "studio", label: w.every, disabled: studio.length === 0 },
    { value: "custom", label: `Selected ${w.many}` },
  ];
  // The artist's own albums and the author's own books; live albums,
  // compilations and co-written books only once asked for, unless one is
  // on disk, asked for or ticked. Radiohead has 27 of 418.
  const [all, setAll] = useState(false);
  const mine = (a: AlbumDetail) => a.studio || a.hasFile || a.wanted || a.queued || !!a.tracks;
  // With none of its own (an artist with only live albums), everything shows.
  const fold = !all && albums.some(mine);
  const shown = fold ? albums.filter((a) => mine(a) || sel.has(a.id)) : albums;
  const hidden = albums.length - shown.length;
  const cta = got?.key === selKey ? got.label : n === 0 ? `Select ${w.many}` : `Get ${what}`;
  const onDisk = albums.filter((a) => a.hasFile).length;
  const changed = () => {
    reload();
    reloadLibrary();
  };

  return (
    <>
      <Crumbs section={w.section} />
      <TitleLayout
        head={
          <TitleHead
            poster={d.poster}
            title={d.title}
            meta={[d.overview, d.year && `since ${d.year}`, w.count(albums.filter((a) => a.studio).length || albums.length), d.sizeOnDisk ? bytes(d.sizeOnDisk) : null]}
            state={onDisk > 0 ? <State tone="have">{onDisk} on disk</State> : d.inLibrary ? <State tone="miss">Nothing on disk</State> : <State tone="none">Not in the library</State>}
            actions={d.inLibrary && <ManageMenu kind={kind} id={d.id} title={d.title} monitored profileId={d.qualityProfileId} onChanged={changed} />}
          />
        }
        aside={
          <GetCard
            options={options}
            value={scope}
            onValueChange={(v) => {
              if (v === "custom" && scope !== "custom") setTicked(new Set(sel));
              setScope(v as Scope);
            }}
            cta={cta}
            onGet={get}
            busy={busy}
            disabled={n === 0}
            plan={plan}
            wantedCount={n}
            search={search}
            units={w.many}
            onChoose={recovery.review}
            chooseLabel={n === 1 ? "Pick release manually" : "Pick releases manually"}
          />
        }
        body={
          <section className="border-t pt-4">
            <SectionHead title={w.list} className="mb-2" />
            {albums.length === 0 && <p className="py-6 text-[13px] text-muted-foreground">{w.none}</p>}
            {shown.map((a) => {
              const on = sel.has(a.id);
              const tone = albumTone(a);
              const tag = albumTag(a);
              const sub = kind === "audiobook" ? bookLine(a) : "";
              return (
                <label key={a.id} className={cn("flex h-14 cursor-pointer items-center gap-4 border-b px-2 hover:bg-card", on && "bg-card")}>
                  <Checkbox checked={on} onCheckedChange={() => toggle(a.id)} aria-label={a.title} />
                  <span className="size-10 shrink-0 overflow-hidden rounded-[2px] bg-muted">
                    <PosterImg src={a.cover} title={a.title} />
                  </span>
                  <span className="w-10 shrink-0 font-mono text-[12px] text-muted-foreground tabular">{a.year ?? ""}</span>
                  <span className="flex min-w-0 flex-1 flex-col">
                    <span className="truncate text-[14px]">{a.title}</span>
                    {sub && <span className="truncate text-[12px] text-muted-foreground">{sub}</span>}
                  </span>
                  {tag && (
                    // A series name is long: on a phone the title needs the room.
                    <Spec dim className={cn("max-w-48", kind === "audiobook" && "hidden sm:inline-flex")}>
                      <span className="truncate">{tag}</span>
                    </Spec>
                  )}
                  <span className="hidden w-40 items-center justify-end gap-2 font-mono text-[12px] text-muted-foreground sm:inline-flex">
                    <Dot tone={tone} />
                    {tone === "miss" ? <span className="text-miss">{albumState(kind, a)}</span> : albumState(kind, a)}
                  </span>
                  <Dot tone={tone} className="sm:hidden" />
                </label>
              );
            })}
            {hidden > 0 && (
              <Button variant="ghost" size="sm" className="mt-2 text-muted-foreground" onClick={() => setAll(true)}>
                Show {hidden} more: {w.others}
              </Button>
            )}
          </section>
        }
      />
      <ReleaseSheet
        open={sheet}
        onOpenChange={setSheet}
        title={d.title}
        detail={what}
        kind={kind}
        state={search}
        plan={plan}
        wanted={selArr}
        grabber={grabber}
        epLabel={(id) => byId.get(id)?.title ?? `1 ${w.one}`}
      />
    </>
  );
}
