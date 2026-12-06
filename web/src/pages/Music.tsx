import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { api, type AlbumDetail, type ArtistDetail, type Release } from "@/lib/api";
import { autoGet } from "@/lib/actions";
import { bytes } from "@/lib/format";
import { useGrabber, useLivePlan, type GrabOpts } from "@/lib/releases";
import { useRouter } from "@/lib/router";
import { useStore } from "@/lib/store";
import { peek } from "@/lib/cache";
import { keys, loadArtist, loadArtistByMbid } from "@/lib/prefetch";
import { useSearch } from "@/lib/useSearch";
import { cn } from "@/lib/utils";
import { Checkbox } from "@/components/ui/checkbox";
import { Dot, Notice, SectionHead, Spec, State, type Tone } from "@/components/kit";
import { ManageMenu } from "@/components/Manage";
import { PosterImg } from "@/components/Poster";
import { ReleaseSheet } from "@/components/ReleaseSheet";
import { Crumbs, GetCard, TitleHead, TitleLayout, TitleSkeleton, type GetOption } from "@/components/Title";

export function MusicPage({ id, mbid }: { id?: number; mbid?: string }) {
  const { library } = useStore();
  const key = id ? keys.artist(id) : keys.artistMbid(mbid ?? "");
  // A hover on the link usually filled the cache already.
  const [d, setD] = useState<ArtistDetail | null>(() => peek<ArtistDetail>(key) ?? null);
  const [error, setError] = useState<string | null>(null);
  const shown = useRef(!!d);
  const load = useCallback(
    (fresh = false) =>
      (id ? loadArtist(id, fresh) : loadArtistByMbid(mbid ?? "", fresh))
        .then((x) => {
          shown.current = true;
          setD(x);
        })
        // A failed refresh keeps the page that is on screen.
        .catch((e) => !shown.current && setError(String(e.message ?? e))),
    [id, mbid],
  );
  useEffect(() => {
    load();
  }, [load]);
  if (error) return <Notice tone="bad">{error}</Notice>;
  if (!d) return <TitleSkeleton section="Music" known={library.find((i) => i.kind === "music" && (id ? i.id === id : i.mbid === mbid))} />;
  return <ArtistView d={d} reload={() => load(true)} />;
}

type Scope = "latest" | "missing" | "studio" | "custom";

const albumTone = (a: AlbumDetail): Tone => (a.hasFile ? "have" : a.queued ? "live" : a.wanted ? "miss" : "none");
const albumState = (a: AlbumDetail) =>
  a.hasFile ? `${a.tracks} tracks · ${bytes(a.size ?? 0)}` : a.queued ? "downloading" : a.tracks ? `${a.tracks} tracks, incomplete` : a.wanted ? "missing" : "";
const albumKind = (a: AlbumDetail) => (a.type && a.type !== "Album" ? a.type : "");

function ArtistView({ d, reload }: { d: ArtistDetail; reload: () => void }) {
  const { reloadActivity, reloadLibrary } = useStore();
  const { navigate, search: params } = useRouter();
  const albums = d.albums;
  const byId = useMemo(() => new Map(albums.map((a) => [a.id, a])), [albums]);
  const latest = useMemo(() => [...albums].reverse().find((a) => a.studio && a.type !== "EP") ?? albums[albums.length - 1], [albums]);
  const missing = albums.filter((a) => a.wanted && !a.hasFile && !a.queued).map((a) => a.id);
  const studio = albums.filter((a) => a.studio && !a.hasFile).map((a) => a.id);

  // What a returning visitor most likely wants first: what is missing, else the newest album.
  const [scope, setScope] = useState<Scope>(() => (missing.length ? "missing" : "latest"));
  const [ticked, setTicked] = useState<Set<number>>(new Set());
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
  const what = n === 1 ? (byId.get(selArr[0])?.title ?? "1 album") : `${n} albums`;

  // One stream: the artist's query brings every album and discography; a few
  // selected albums get queries of their own.
  const streams = useMemo(() => {
    const s: Record<string, string> = d.inLibrary ? { kind: "music", id: String(d.id) } : { kind: "music", mbid: d.mbid ?? "" };
    if (n > 0 && n <= 3) s.albums = selKey;
    return [s];
  }, [d.id, d.mbid, d.inLibrary, n, selKey]);
  const search = useSearch(`music:${d.mbid}`, streams);
  const relevant = useCallback((r: Release) => (r.covers ?? []).some((c) => sel.has(c)), [sel]);
  const plan = useLivePlan(search, relevant, selArr, "music");

  const later = useRef(0);
  const after = (artistId?: number) => {
    reloadActivity();
    clearTimeout(later.current);
    later.current = window.setTimeout(() => {
      reloadLibrary();
      if (!d.inLibrary && artistId) navigate(`/music/${artistId}`, { replace: true });
      else reload();
    }, 1200);
  };

  const grabber = useGrabber(
    useCallback(
      async (r: Release, opts: GrabOpts) => {
        const covers = r.covers ?? [];
        const fills = covers.filter((c) => sel.has(c));
        const res = await api.grab({ kind: "music", artistId: d.inLibrary ? d.id : 0, mbid: d.mbid, albumIds: fills.length ? fills : covers, release: r, force: opts.force });
        if (res.ok) after(res.artistId);
        return res;
      },
      // eslint-disable-next-line react-hooks/exhaustive-deps
      [d, sel],
    ),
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
        if (await grabber.grabAll(plan.picks.map((x) => x.release))) markGot();
      } else {
        const res = await autoGet({ kind: "music", artistId: d.inLibrary ? d.id : 0, mbid: d.mbid, albums: selArr }, what);
        if (res) {
          markGot();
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
    ...(missing.length ? [{ value: "missing", label: `Missing albums (${missing.length})` }] : []),
    { value: "studio", label: "Every studio album", disabled: studio.length === 0 },
    { value: "custom", label: "Selected albums" },
  ];
  const cta = got?.key === selKey ? got.label : n === 0 ? "Select albums" : `Get ${what}`;
  const onDisk = albums.filter((a) => a.hasFile).length;
  const changed = () => {
    reload();
    reloadLibrary();
  };

  return (
    <>
      <Crumbs section="Music" />
      <TitleLayout
        head={
          <TitleHead
            poster={d.poster}
            title={d.title}
            meta={[d.overview, d.year && `since ${d.year}`, `${albums.length} albums and EPs`, d.sizeOnDisk ? bytes(d.sizeOnDisk) : null]}
            state={onDisk > 0 ? <State tone="have">{onDisk} on disk</State> : d.inLibrary ? <State tone="miss">Nothing on disk</State> : <State tone="none">Not in the library</State>}
            actions={d.inLibrary && <ManageMenu kind="music" id={d.id} title={d.title} monitored profileId={d.qualityProfileId} onChanged={changed} />}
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
            onChoose={() => setSheet(true)}
            chooseLabel={n === 1 ? "Pick release manually" : "Pick releases manually"}
          />
        }
        body={
          <section className="border-t pt-4">
            <SectionHead title="Albums" className="mb-2" />
            {albums.length === 0 && <p className="py-6 text-[13px] text-muted-foreground">No albums or EPs are listed for this artist.</p>}
            {albums.map((a) => {
              const on = sel.has(a.id);
              const tone = albumTone(a);
              const tag = albumKind(a);
              return (
                <label key={a.id} className={cn("flex h-14 cursor-pointer items-center gap-4 border-b px-2 hover:bg-card", on && "bg-card")}>
                  <Checkbox checked={on} onCheckedChange={() => toggle(a.id)} aria-label={a.title} />
                  <span className="size-10 shrink-0 overflow-hidden rounded-[2px] bg-muted">
                    <PosterImg src={a.cover} title={a.title} />
                  </span>
                  <span className="w-10 shrink-0 font-mono text-[12px] text-muted-foreground tabular">{a.year ?? ""}</span>
                  <span className="min-w-0 flex-1 truncate text-[14px]">{a.title}</span>
                  {tag && <Spec dim>{tag}</Spec>}
                  <span className="hidden w-40 items-center justify-end gap-2 font-mono text-[12px] text-muted-foreground sm:inline-flex">
                    <Dot tone={tone} />
                    {tone === "miss" ? <span className="text-miss">{albumState(a)}</span> : albumState(a)}
                  </span>
                  <Dot tone={tone} className="sm:hidden" />
                </label>
              );
            })}
          </section>
        }
      />
      <ReleaseSheet
        open={sheet}
        onOpenChange={setSheet}
        title={d.title}
        detail={what}
        kind="music"
        state={search}
        plan={plan}
        wanted={selArr}
        grabber={grabber}
        epLabel={(id) => byId.get(id)?.title ?? "1 album"}
      />
    </>
  );
}
