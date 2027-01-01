import { memo, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { Bookmark, Check, ChevronRight, Download, ListChecks, Radar, RefreshCw, RotateCcw, ShieldCheck, Trash2 } from "lucide-react";
import type { CSSProperties, Dispatch, ReactNode, RefObject, SetStateAction } from "react";
import { api, type EpisodeAction, type EpisodeDetail, type Release, type SeriesDetail, type VerifyRecord } from "@/lib/api";
import { keys, loadSeries, loadSeriesByTvdb, loadSettings, savedBehaviour } from "@/lib/prefetch";
import { autoGet, run } from "@/lib/actions";
import { bytes, plural, epCode, pad, pct } from "@/lib/format";
import { useGrabber, useLivePlan } from "@/lib/releases";
import { usePointerSelect } from "@/lib/select";
import { useKeeper, useActivity, useStore } from "@/lib/store";
import { baseName, jobTag, useConverting } from "@/lib/transcode";
import { forEpisodes, isBlocking, probePending, tag } from "@/lib/verify";
import { useSearch } from "@/lib/useSearch";
import { cn } from "@/lib/utils";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogTitle } from "@/components/ui/dialog";
import { ContextMenu, ContextMenuContent, ContextMenuItem, ContextMenuLabel, ContextMenuSeparator, ContextMenuTrigger } from "@/components/ui/context-menu";
import { DropdownMenuItem, DropdownMenuLabel, DropdownMenuSeparator } from "@/components/ui/dropdown-menu";
import { Bar, Notice, SameWidth, Spec, State } from "@/components/kit";
import { Checkbox } from "@/components/ui/checkbox";
import { TORRENT_OPTION, useConfirm } from "@/components/Confirm";
import { ManageMenu, MonitorToggle, RowMenu, SelectionBar } from "@/components/Manage";
import { ReleaseSheet, useReleaseSheet } from "@/components/ReleaseSheet";
import { VerdictBadge, useVerdictActions } from "@/components/Verdict";
import { Crumbs, GetCard, TitleHead, TitleLayout, TitleSkeleton, useAfterGrab, useGot, useTitleDetail, useTitleLanguages, type GetOption } from "@/components/Title";

export function SeriesPage({ id, tvdb, tmdb }: { id?: number; tvdb?: number; tmdb?: number }) {
  const { library } = useStore();
  const key = id ? keys.series(id) : keys.seriesTvdb(tvdb ?? 0, tmdb);
  const { detail: d, error, reload } = useTitleDetail(key, (fresh) => id ? loadSeries(id, fresh) : loadSeriesByTvdb(tvdb ?? 0, tmdb, fresh));
  const [prefs, setPrefs] = useState(savedBehaviour);
  useEffect(() => {
    loadSettings()
      .then((s) => setPrefs(s.settings.behaviour))
      .catch(() => {});
  }, []);
  if (error) return <Notice tone="bad">{error}</Notice>;
  if (!d) return <TitleSkeleton section="Shows" known={library.find((i) => i.kind === "tv" && (id ? i.id === id : tvdb ? i.tvdbId === tvdb : !!tmdb && i.tmdbId === tmdb))} />;
  return <SeriesView d={d} reload={reload} prefetch={prefs?.prefetch ?? false} watchFirst={prefs?.watchFirst ?? true} />;
}

type Scope = "missing" | "all" | "season" | "custom";

export function seriesStreams(
  d: Pick<SeriesDetail, "inLibrary" | "id" | "tvdbId" | "tmdbId">,
  ids: number[],
  seasons: number[],
  { prefetch, requested }: { prefetch: boolean; requested: boolean },
): Record<string, string>[] {
  // Get can run on the server without opening any browser streams.
  if (!prefetch && !requested) return [];
  const target: Record<string, string> = d.inLibrary ? { id: String(d.id) } : { tvdb: String(d.tvdbId ?? 0), tmdb: String(d.tmdbId ?? 0) };
  // One plan lets each indexer see the selection before it starts any prefetch.
  const plan: Record<string, string> = { kind: "tv", ...target };
  if (prefetch || ids.length > 3) plan.show = "1";
  if (ids.length <= 3) {
    const episodes = ids.filter((id) => id > 0);
    if (episodes.length) plan.episodes = episodes.join(",");
  }
  if (seasons.length && (ids.length <= 3 || seasons.length === 1)) plan.seasons = seasons.join(",");
  return plan.show || plan.episodes || plan.seasons ? [plan] : [];
}

function epState(e: EpisodeDetail): "have" | "live" | "miss" | "unaired" {
  if (e.hasFile) return "have";
  if (e.queued) return "live";
  if (e.aired) return "miss";
  return "unaired";
}

export function episodeFiles(episodes: EpisodeDetail[], all?: EpisodeDetail[]) {
  const key = (e: EpisodeDetail) => e.file?.id || e.file?.path;
  const files = new Map<number | string, number>();
  let unknown = false;
  for (const e of episodes) {
    if (!e.hasFile) continue;
    const k = key(e);
    if (k) files.set(k, e.file!.size);
    else unknown = true;
  }
  const siblings: EpisodeDetail[] = [];
  if (all) {
    const selected = new Set(episodes.map((e) => e.id));
    for (const e of all) {
      const k = key(e);
      if (k && e.hasFile && !selected.has(e.id) && files.has(k)) siblings.push(e);
    }
  }
  const size = [...files.values()].reduce((sum, n) => sum + n, 0);
  return { count: files.size, size, unknown, siblings };
}

function SeriesView({ d, reload, prefetch, watchFirst }: { d: SeriesDetail; reload: () => void; prefetch: boolean; watchFirst: boolean }) {
  const { reloadLibrary, verify } = useStore();
  const { activity } = useActivity();
  const { app, roarr } = useKeeper("tv");
  const seasons = useMemo(() => d.seasons.filter((s) => s.episodes.length > 0 || d.synthetic), [d]);
  const allEps = useMemo(() => seasons.flatMap((s) => s.episodes), [seasons]);
  const checks = useMemo(() => d.inLibrary ? forEpisodes(verify, d, allEps) : new Map<number, VerifyRecord>(), [verify, d, allEps]);
  const verdict = useVerdictActions();
  const converting = useConverting("tv", d.inLibrary ? d.id : 0);
  const byId = useMemo(() => new Map(allEps.map((e) => [e.id, e])), [allEps]);
  const missing = useMemo(() => allEps.filter((e) => e.season > 0 && e.aired && !e.hasFile && !e.queued).map((e) => e.id), [allEps]);
  const everything = useMemo(() => allEps.filter((e) => e.season > 0 && e.aired).map((e) => e.id), [allEps]);

  // The season offered as a one-click option: where the gaps start, or the
  // latest season; for shows not in Sonarr yet, the first one.
  const focusSeason = useMemo(() => {
    const regular = seasons.filter((s) => s.number > 0);
    if (!d.inLibrary) return regular[0]?.number ?? seasons[0]?.number ?? 1;
    const gap = missing.length ? byId.get(missing[0])?.season : undefined;
    return gap ?? regular[regular.length - 1]?.number ?? 1;
  }, [seasons, missing, byId, d.inLibrary]);

  const seasonWanted = useCallback(
    (n: number) => {
      const s = seasons.find((x) => x.number === n);
      if (!s) return [];
      const aired = s.episodes.filter((e) => e.aired);
      const miss = aired.filter((e) => !e.hasFile && !e.queued);
      return (miss.length ? miss : aired).map((e) => e.id);
    },
    [seasons],
  );

  const [scope, setScope] = useState<Scope>(() => {
    if (!d.inLibrary) return seasons.filter((s) => s.number > 0).length > 1 ? "season" : "all";
    return missing.length ? "missing" : "custom";
  });
  const [ticked, setTicked] = useState<Set<number>>(new Set());
  const [openSeasons, setOpenSeasons] = useState<Set<number>>(() => new Set(seasons.length === 1 ? [seasons[0].number] : [focusSeason]));
  const [sheet, setSheet] = useReleaseSheet();
  const [keepSearching, setKeepSearching] = useState(false);
  const { got, markGot } = useGot("episodes");
  const gotSet = useMemo(() => new Set(got?.ids ?? []), [got]);
  // Live progress per episode code, from the download queue.
  const liveOf = useMemo(() => {
    const m = new Map<string, { progress: number; eta?: string }>();
    if (!d.inLibrary) return m;
    for (const a of activity) if (a.href === `/tv/${d.id}` && a.subtitle) m.set(a.subtitle, a);
    return m;
  }, [activity, d.id, d.inLibrary]);
  const confirm = useConfirm();
  const lib = d.inLibrary;
  // Monitoring flips show at once; the reload that follows confirms them.
  const [monOverride, setMonOverride] = useState<Map<number, boolean>>(new Map());
  useEffect(() => setMonOverride(new Map()), [d]);
  const isMon = (e: EpisodeDetail) => monOverride.get(e.id) ?? e.monitored;
  const anchor = useRef<number | null>(null);

  const selected = useMemo(() => {
    const ids = scope === "missing" ? missing : scope === "all" ? everything : scope === "season" ? seasonWanted(focusSeason) : [...ticked];
    return [...ids].sort((a, b) => a - b);
  }, [scope, missing, everything, seasonWanted, focusSeason, ticked]);
  const sel = useMemo(() => new Set(selected), [selected]);
  const selArr = useMemo(() => selected.filter((id) => !byId.get(id)?.queued), [selected, byId]);
  const queuedCount = selected.length - selArr.length;
  const wanted = useMemo(() => new Set(selArr), [selArr]);
  const episodeDisplay = (e: EpisodeDetail) => {
    const swept = gotSet.has(e.id);
    const st = swept && e.aired && !e.hasFile ? "live" : epState(e);
    return { swept, st, on: sel.has(e.id) } as const;
  };
  const selKey = selArr.join(",");
  const selectedSeasons = useMemo(
    () => [...new Set(selArr.map((id) => byId.get(id)?.season).filter((x) => x !== undefined))].sort((a, b) => a - b),
    [selArr, byId],
  );
  const streams = seriesStreams(d, selArr, selectedSeasons, { prefetch, requested: sheet || keepSearching });
  const langs = useTitleLanguages("tv", d.tvdbId, d);
  const search = useSearch(`${d.key}|${langs.key}`, streams);

  const relevant = useCallback(
    (r: Release) => {
      if (!r.covers || r.covers.length === 0) return d.synthetic === true && r.match;
      return r.covers.some((id) => wanted.has(id)) && r.covers.every((id) => wanted.has(id) || (roarr && sel.has(id) && byId.get(id)?.queued));
    },
    [wanted, d.synthetic, roarr, sel, byId],
  );
  const plan = useLivePlan(search, relevant, selArr, "tv");

  const afterGrab = useAfterGrab(d, reload);

  const recovery = {
    review: () => setSheet(true),
    retry: () => {
      setKeepSearching(true);
      search.retry();
    },
  };
  const grabber = useGrabber(
    plan, selArr, d,
    useCallback(
      async (r, opts) => {
        const res = await api.grab({
          kind: "tv",
          seriesId: d.inLibrary ? d.id : 0,
          tvdbId: d.tvdbId,
          tmdbId: d.tmdbId,
          episodeIds: opts.fills,
          release: r,
          force: opts.force,
          watchFirst: opts.watchFirst,
        });
        if (res.ok) afterGrab(res.seriesId, undefined, opts.hasSent);
        return res;
      },
      // eslint-disable-next-line react-hooks/exhaustive-deps
      [d],
    ),
    recovery.review,
  );

  const label = (id: number) => {
    const e = byId.get(id);
    if (!e) return `#${id}`;
    return d.anime && e.absolute ? `#${e.absolute}` : epCode(e.season, e.number);
  };

  const confirmReplacements = async (ids: number[], allowMissing = false) => {
    const have = lib ? onDisk(ids) : [];
    if (!have.length) return true;
    const rest = ids.filter((id) => !byId.get(id)?.hasFile);
    const a = await confirm({
      title: rest.length ? `${have.length} of these are already on disk` : have.length === 1 ? `${label(have[0].id)} is already on disk` : "These are already on disk",
      body: deletionWarning(have, true),
      confirm: have.length === 1 ? "Replace it" : `Replace ${have.length}`,
      alt: allowMissing && rest.length ? `Only get the ${rest.length} missing` : undefined,
      danger: true,
    });
    if (!a) return false;
    if (a.action === "alt") {
      tickOnly(rest);
      const res = await autoGet({ kind: "tv", seriesId: d.id, episodeIds: rest }, plural(rest.length, "missing episode"), recovery);
      if (res) {
        markGot(rest, rest.length === 1 ? label(rest[0]) : plural(rest.length, "episode"), res.sent);
        afterGrab(res.confirmed.seriesId);
      }
      return false;
    }
    if (!(await run(`Deleting ${describe(have)}…`, () => api.episodes(d, "delete", have.map((e) => e.id), { keepMonitored: true })))) return false;
    changed();
    return true;
  };

  const get = async (pending: number[] | null) => {
    const ids = pending ?? selArr;
    if (!(await confirmReplacements(ids, true))) return;
    if (pending) {
      if (await grabber.grabAll(plan.picks, { watchFirst })) markGot(selArr, ctaWhat, ids);
    } else {
      const res = await autoGet({ kind: "tv", seriesId: lib ? d.id : 0, tvdbId: d.tvdbId, tmdbId: d.tmdbId, episodeIds: ids }, scopeTitle, recovery);
      if (res) {
        markGot(ids, ctaWhat, res.sent);
        afterGrab(res.confirmed.seriesId);
      }
    }
  };

  // Click ticks one episode; shift-click ticks (or unticks) the whole run
  // from the last one clicked, across seasons.
  const toggle = (e: EpisodeDetail, range = false) => {
    const n = new Set(scope === "custom" ? ticked : sel);
    const on = !n.has(e.id);
    let ids = [e.id];
    if (range && anchor.current !== null) {
      const order = allEps.filter((x) => x.aired).map((x) => x.id);
      const i = order.indexOf(anchor.current);
      const j = order.indexOf(e.id);
      if (i >= 0 && j >= 0) ids = order.slice(Math.min(i, j), Math.max(i, j) + 1);
    }
    for (const id of ids) {
      if (on) n.add(id);
      else n.delete(id);
    }
    anchor.current = e.id;
    setTicked(n);
    setScope("custom");
  };
  const tickOnly = (ids: number[]) => {
    setTicked(new Set(ids));
    setScope("custom");
  };
  const clearTicks = useCallback(() => {
    setTicked(new Set());
    anchor.current = null;
  }, []);
  const tickSeason = (num: number) => {
    const ids = seasons.find((s) => s.number === num)?.episodes.filter((e) => e.aired).map((e) => e.id) ?? [];
    const all = ids.every((x) => sel.has(x));
    const n = new Set(scope === "custom" ? ticked : sel);
    for (const x of ids) {
      if (all) n.delete(x);
      else n.add(x);
    }
    setTicked(n);
    setScope("custom");
  };

  // ---- Managing what is on disk -------------------------------------------

  const onDisk = (ids: number[]) => ids.map((id) => byId.get(id)).filter((e): e is EpisodeDetail => !!e?.hasFile);
  const deletionWarning = (eps: EpisodeDetail[], replacing: boolean) => {
    const { count, size, unknown, siblings } = episodeFiles(eps, allEps);
    return (
      <>
        <p>
          Deletes {unknown ? "the selected files" : plural(count, "file")}{!unknown && size > 0 && ` (${bytes(size)})`}.
          {" "}{replacing ? "Only the selected episodes will be requested again." : roarr ? "There is no recycle bin." : `${app} uses its recycle bin when one is set up. Otherwise the files are gone.`}
        </p>
        {siblings.length > 0 && <p className="text-bad">This also deletes {siblings.map((e) => label(e.id)).join(", ")} because the file is shared.</p>}
        {unknown && <p className="text-bad">File details are unavailable. Any other episodes in the same files will also be deleted.</p>}
      </>
    );
  };
  const describe = (eps: EpisodeDetail[]) => (eps.length === 1 ? label(eps[0].id) : plural(eps.length, "episode"));
  const changed = () => {
    reload();
    reloadLibrary();
  };

  const episodesDo = async (action: EpisodeAction, ids: number[], pending: string) => {
    if (await run(pending, () => api.episodes(d, action, ids))) changed();
  };

  const setMonitored = async (ids: number[], on: boolean, season?: number) => {
    setMonOverride((m) => new Map([...m, ...ids.map((id) => [id, on] as const)]));
    const action = on ? "Monitoring" : "Unmonitoring";
    const ok = await run(
      season == null ? `${action}…` : `${action} season ${season}…`,
      async () => {
        if (season != null) await api.patchTitle(d, { monitored: on, season });
        return api.episodes(d, on ? "monitor" : "unmonitor", ids);
      },
      season == null ? undefined : `Season ${season} ${on ? "monitored" : "unmonitored"}`,
    );
    if (!ok) {
      setMonOverride((m) => {
        const next = new Map(m);
        for (const id of ids) if (next.get(id) === on) next.delete(id);
        return next;
      });
    }
    if (ok || season != null) changed();
  };

  const deleteFiles = async (ids: number[]) => {
    const eps = onDisk(ids);
    if (!eps.length) return;
    const a = await confirm({
      title: `Delete ${describe(eps)} from disk?`,
      body: deletionWarning(eps, false),
      // roarr stops monitoring what it deletes by itself.
      options: roarr ? [TORRENT_OPTION] : [{ id: "unmonitor", label: "Stop monitoring", hint: `so ${app} does not download them again`, checked: true }],
      confirm: "Delete",
      danger: true,
    });
    if (!a) return;
    const ok = await run(`Deleting ${describe(eps)}…`, async () => {
      const res = await api.episodes(d, "delete", eps.map((e) => e.id), { removeTorrent: a.checked.torrent });
      if (a.checked.unmonitor) await api.episodes(d, "unmonitor", eps.map((e) => e.id));
      return res;
    });
    if (ok) {
      clearTicks();
      changed();
    }
  };

  const replace = async (selection: number[], pick = false) => {
    const ids = selection.filter((id) => !byId.get(id)?.queued);
    const eps = onDisk(ids);
    if (!eps.length) return;
    const a = await confirm({
      title: `Replace ${describe(eps)}?`,
      body: deletionWarning(eps, true),
      options: [{ id: "pick", label: "Pick the release manually", checked: pick }],
      confirm: "Replace",
      danger: true,
    });
    if (!a) return;
    if (!(await run(`Deleting ${describe(eps)}…`, () => api.episodes(d, "delete", eps.map((e) => e.id), { keepMonitored: true })))) return;
    tickOnly(ids);
    if (a.checked.pick) {
      setSheet(true);
      changed();
      return;
    }
    const res = await autoGet({ kind: "tv", seriesId: d.id, episodeIds: ids }, describe(eps), recovery);
    if (res?.complete) clearTicks();
    afterGrab();
  };

  const getNow = async (ids: number[]) => {
    tickOnly(ids);
    const res = await autoGet({ kind: "tv", seriesId: lib ? d.id : 0, tvdbId: d.tvdbId, tmdbId: d.tmdbId, episodeIds: ids }, ids.length === 1 ? label(ids[0]) : plural(ids.length, "episode"), recovery);
    if (res) {
      if (res.complete) clearTicks();
      afterGrab(res.confirmed.seriesId);
    }
  };

  const choose = (ids: number[]) => {
    tickOnly(ids);
    setSheet(true);
  };

  // Actions for every ticked episode, when one of several is right-clicked.
  const bulkMenu = (C: MenuParts) => (
    <>
      <C.Label className="text-xs font-normal text-muted-foreground">{plural(tickedArr.length, "episode")} selected</C.Label>
      {tickedMissing.length > 0 && (
        <C.Item onSelect={() => getNow(tickedMissing)}>
          <Download /> Get {plural(tickedMissing.length, "missing episode")}
        </C.Item>
      )}
      <C.Item disabled={!n} onSelect={() => setSheet(true)}>
        <ListChecks /> Pick releases manually
      </C.Item>
      {lib && tickedOnDisk.length > 0 && (
        <C.Item onSelect={() => replace(tickedOnDisk.map((e) => e.id))}>
          <RefreshCw /> Replace {fileLabel}
        </C.Item>
      )}
      {lib && (
        <C.Item onSelect={() => setMonitored(tickedArr, !allMon)}>
          <Bookmark /> {allMon ? "Unmonitor" : "Monitor"}
        </C.Item>
      )}
      <C.Item onSelect={clearTicks}>
        <Check /> Deselect all
      </C.Item>
      {lib && tickedOnDisk.length > 0 && (
        <>
          <C.Sep />
          <C.Item variant="destructive" onSelect={() => deleteFiles(tickedArr)}>
            <Trash2 /> Delete {fileLabel}
          </C.Item>
        </>
      )}
    </>
  );

  const tickedArr = scope === "custom" ? selected : [];
  const tickedOnDisk = onDisk(tickedArr);
  const files = episodeFiles(tickedOnDisk);
  const fileLabel = files.unknown ? "files" : plural(files.count, "file");
  const tickedMissing = tickedArr.filter((id) => {
    const e = byId.get(id);
    return e && !e.hasFile && !e.queued;
  });
  const allMon = tickedArr.every((id) => {
    const e = byId.get(id);
    return e ? isMon(e) : true;
  });

  // Drag down the list (or press and hold, then move) to tick a run of episodes.
  const tickedKeys = useMemo(() => new Set(tickedArr.map(String)), [tickedArr]);
  const onPaint = useCallback((next: Set<string>) => {
    setTicked(new Set([...next].map(Number)));
    setScope("custom");
  }, []);
  const pointer = usePointerSelect({ selected: tickedKeys, onChange: onPaint, paintOnDrag: true, clearOnBlankClick: false });

  // Only the open context menu needs the whole selection. Row events use
  // the handlers from the last commit even when a row skipped that render.
  const [contextId, setContextId] = useState<number>();
  const actions = { toggle, setMonitored, verdict, replace, getNow, choose, episodesDo, deleteFiles, swallowClick: pointer.swallowClick };
  const rowActions = useRef(actions);
  useLayoutEffect(() => {
    rowActions.current = actions;
  });

  const onDiskIds = allEps.filter((e) => e.hasFile).map((e) => e.id);
  const n = selArr.length;
  const hasAired = everything.length > 0 || allEps.some((e) => e.aired);
  const unmonitored = allEps.filter((e) => sel.has(e.id) && !e.hasFile && !e.queued && !isMon(e)).map((e) => e.id);
  const scopeTitle =
    scope === "all" && !queuedCount ? "the whole show" : scope === "missing" ? `${n} missing episode${n === 1 ? "" : "s"}` : n === 1 ? label(selArr[0]) : `${n} episodes of ${d.title}`;
  const ordered = useMemo(() => allEps.filter((e) => wanted.has(e.id)).sort((a, b) => a.season - b.season || a.number - b.number), [allEps, wanted]);
  const labels = ordered.map((e) => label(e.id));
  const sheetDetail = n === 1 ? label(selArr[0]) : scope === "season" ? `Season ${focusSeason}, ${n} episodes` : labels.length <= 8 ? labels.join(", ") : `${rangeLabel(labels)}, ${n} episodes`;
  const regularSeasons = seasons.filter((s) => s.number > 0).length;
  // The release sheet's covers strip: every episode of the seasons the selection touches.
  const sheetCells = useMemo(() => {
    const tone = { have: "have", live: "live", miss: "miss", unaired: "none" } as const;
    const cells = seasons.filter((s) => selectedSeasons.includes(s.number)).flatMap((s) => s.episodes.map((e) => ({ id: e.id, tone: tone[epState(e)] })));
    const first = selectedSeasons[0];
    const last = selectedSeasons[selectedSeasons.length - 1];
    const label = first === undefined ? "" : first === last ? `S${pad(first)}` : `S${pad(first)}–S${pad(last)}`;
    return { cells, label };
  }, [selectedSeasons, seasons]);
  const ctaWhat =
    scope === "all" && !queuedCount
      ? "the whole show"
      : scope === "season" && n === seasonWanted(focusSeason).length && n === (seasons.find((s) => s.number === focusSeason)?.episodes.filter((e) => e.aired).length ?? -1)
        ? `Season ${focusSeason}`
        : d.anime
          ? n === 1
            ? label(selArr[0])
            : `${n} episodes`
          : episodeRange(ordered);
  const cta = n === 0 ? "Select episodes" : `Get ${ctaWhat}`;

  const options: GetOption[] = [
    ...(d.inLibrary ? [{ value: "missing", label: "Missing", disabled: missing.length === 0 }] : []),
    ...(regularSeasons > 1 || !d.inLibrary ? [{ value: "season", label: `Season ${focusSeason}` }] : []),
    { value: "all", label: "Whole show" },
    { value: "custom", label: "Selected episodes" },
  ];

  // "2022–present" for a running show, "2015–2022" for an ended one.
  const lastAired = allEps.filter((e) => e.aired && e.airDate).at(-1)?.airDate?.slice(0, 4);
  const years = d.year ? (d.status === "ended" ? (lastAired && lastAired !== String(d.year) ? `${d.year}–${lastAired}` : String(d.year)) : `${d.year}–present`) : undefined;

  return (
    <>
      <Crumbs section="Shows" />
      <TitleLayout
        head={
          <TitleHead
            poster={d.poster}
            title={d.title}
            meta={[years, d.anime && "anime", d.runtime && `${d.runtime} min`, lib && d.sizeOnDisk ? bytes(d.sizeOnDisk) : null]}
            state={!d.inLibrary ? <State tone="none">Not in {app}</State> : !d.monitored ? <State tone="none">Not monitored</State> : undefined}
            actions={
              lib && (
                <ManageMenu item={d} onChanged={changed}>
                  <DropdownMenuItem disabled={!onDiskIds.length} onSelect={() => deleteFiles(onDiskIds)}>
                    <Trash2 /> Delete every file
                  </DropdownMenuItem>
                </ManageMenu>
              )
            }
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
            grabber={grabber}
            confirmation={got?.key === selKey ? got.label : undefined}
            plan={plan}
            queuedCount={queuedCount}
            wantedCount={n}
            search={search}
            units="episodes"
            onMonitor={d.inLibrary && d.monitored && unmonitored.length ? () => episodesDo("monitor", unmonitored, "Monitoring…") : undefined}
            onChoose={recovery.review}
            languages={langs}
          />
        }
        body={
          <div className="select-none" onMouseDown={pointer.onMouseDown}>
            {seasons.map((s) => {
              const aired = s.episodes.filter((e) => e.aired);
              const haveS = aired.filter((e) => e.hasFile).length;
              const isOpen = openSeasons.has(s.number);
              const allTicked = aired.length > 0 && aired.every((e) => sel.has(e.id));
              const seasonName = s.number === 0 ? "Specials" : `Season ${s.number}`;
              const seasonMon = s.episodes.length > 0 ? s.episodes.some(isMon) : s.monitored;
              const seasonMissing = aired.filter((e) => !e.hasFile && !e.queued).map((e) => e.id);
              const seasonFiles = episodeFiles(s.episodes);
              const format = seasonFormat(s.episodes);
              // The sweep: each grabbed cell lights after its share of 300 ms.
              const gotHere = s.episodes.filter((e) => gotSet.has(e.id));
              return (
                <section key={s.number} className="border-t py-4">
                  <div className="flex min-h-8 items-center gap-2">
                    <button
                      className="flex min-w-0 flex-1 cursor-pointer items-center gap-2 text-left outline-none focus-visible:underline"
                      aria-expanded={isOpen}
                      onClick={() => {
                        const next = new Set(openSeasons);
                        if (next.has(s.number)) next.delete(s.number);
                        else next.add(s.number);
                        setOpenSeasons(next);
                      }}
                    >
                      <ChevronRight className={cn("size-4 shrink-0 text-muted-foreground transition-transform", isOpen && "rotate-90")} />
                      <b className="text-[16px] font-medium whitespace-nowrap">{seasonName}</b>
                      {format && <span className="ml-1 truncate font-mono text-[12px] text-muted-foreground">{format}</span>}
                    </button>
                    {aired.length > 0 && (
                      <Button variant="ghost" size="xs" className="h-8 px-2 text-[13px] font-normal text-muted-foreground" onClick={() => tickSeason(s.number)}>
                        <SameWidth shown={allTicked ? "Deselect" : "Select"} other={allTicked ? "Select" : "Deselect"} />
                      </Button>
                    )}
                    {lib && (
                      <>
                        <MonitorToggle on={seasonMon} label={seasonName} onToggle={() => setMonitored(s.episodes.map((e) => e.id), !seasonMon, s.number)} />
                        <RowMenu label={`${seasonName} actions`}>
                          <DropdownMenuLabel className="font-mono text-[11px] font-normal text-muted-foreground">
                            {seasonName}
                            {!seasonFiles.unknown && seasonFiles.size ? `, ${bytes(seasonFiles.size)}` : ""}
                          </DropdownMenuLabel>
                          <DropdownMenuItem disabled={aired.length === 0} onSelect={() => tickOnly(aired.map((e) => e.id))}>
                            <ListChecks /> Select only this season
                          </DropdownMenuItem>
                          <DropdownMenuItem disabled={seasonMissing.length === 0} onSelect={() => getNow(seasonMissing)}>
                            <Download /> Get the missing
                          </DropdownMenuItem>
                          <DropdownMenuItem disabled={haveS === 0} onSelect={() => replace(aired.map((e) => e.id))}>
                            <RefreshCw /> Replace the season
                          </DropdownMenuItem>
                          <DropdownMenuItem disabled={seasonMissing.length === 0} onSelect={() => episodesDo("search", seasonMissing, `Asking ${app}…`)}>
                            <Radar /> {app} search
                          </DropdownMenuItem>
                          <DropdownMenuSeparator />
                          <DropdownMenuItem variant="destructive" disabled={haveS === 0} onSelect={() => deleteFiles(s.episodes.map((e) => e.id))}>
                            <Trash2 /> Delete season files
                          </DropdownMenuItem>
                        </RowMenu>
                      </>
                    )}
                  </div>

                  {s.episodes.length > 0 && (
                    <div className="mt-4 flex flex-wrap gap-x-2 gap-y-3 pl-6">
                      {s.episodes.map((e) => {
                        const { swept, st, on } = episodeDisplay(e);
                        const code = label(e.id);
                        const absolute = d.anime && e.absolute;
                        const number = absolute || pad(e.number);
                        const episode = absolute ? code : `${seasonName}, episode ${number}`;
                        const rec = checks.get(e.id);
                        const failed = !!rec && isBlocking(rec);
                        const delay = swept ? (gotHere.indexOf(e) / Math.max(1, gotHere.length)) * 300 : 0;
                        return (
                          <button
                            key={e.id}
                            type="button"
                            data-sel={e.aired ? String(e.id) : undefined}
                            disabled={!e.aired}
                            aria-pressed={on}
                            aria-label={`${episode}, ${e.title}: ${st === "have" ? "on disk" : st === "live" ? "downloading" : st === "miss" ? "missing" : "not aired"}${failed ? `, ${tag(rec)}` : ""}`}
                            title={`${code} ${e.title}${e.file ? `\n${[e.file.quality, e.file.codec, bytes(e.file.size)].filter(Boolean).join(" ")}` : ""}`}
                            onClick={(ev) => {
                              if (pointer.swallowClick()) return;
                              toggle(e, ev.shiftKey);
                            }}
                            style={{ "--sweep": `${delay}ms` } as CSSProperties}
                            className={cn(
                              "cell transition-colors duration-0 [transition-delay:var(--sweep)] focus-visible:ring-2 focus-visible:ring-ring/60 motion-reduce:[transition-delay:0ms]",
                              "after:absolute after:inset-x-0 after:-bottom-[6px] after:h-[2px] after:bg-white after:opacity-0",
                              st === "have" && "bg-have text-black/80",
                              st === "live" && "bg-live text-black/80",
                              st === "miss" && "bg-miss text-black/80",
                              st === "unaired" && "cursor-default text-muted-foreground/60",
                              failed && "bg-bad text-black/80",
                              on && "after:opacity-100",
                            )}
                          >
                            {number}
                          </button>
                        );
                      })}
                    </div>
                  )}

                  {isOpen && s.episodes.length > 0 && (
                    <div className="mt-4 border-t">
                      {s.episodes.map((e) => {
                        const { st, on } = episodeDisplay(e);
                        const job = e.file && converting.get(baseName(e.file.path));
                        return (
                          <EpisodeRow
                            key={e.id}
                            e={e}
                            code={label(e.id)}
                            anime={d.anime}
                            st={st}
                            on={on}
                            app={lib ? app : undefined}
                            monitored={isMon(e)}
                            check={checks.get(e.id)}
                            conversion={job && jobTag(job)}
                            live={liveOf.get(epCode(e.season, e.number))}
                            actions={rowActions}
                            setContextId={setContextId}
                            bulk={contextId === e.id && on && tickedArr.length > 1 ? bulkMenu(CM) : null}
                          />
                        );
                      })}
                    </div>
                  )}
                </section>
              );
            })}
          </div>
        }
      />
      <Dialog open={sheet && n === 0} onOpenChange={setSheet}>
        <DialogContent>
          <DialogTitle className="pr-6">{d.title}</DialogTitle>
          <DialogDescription>
            {everything.length
              ? `Choose episodes on the show page or browse releases for ${plural(everything.length, "aired episode")}.`
              : hasAired ? "Choose a special on the show page." : "No episodes have aired yet."}
          </DialogDescription>
          <DialogFooter>
            <Button onClick={() => setSheet(false)}>{hasAired ? "Choose episodes" : "Close"}</Button>
            {everything.length > 0 && <Button variant="outline" onClick={() => setScope("all")}>Browse whole show</Button>}
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <ReleaseSheet
        open={sheet && n > 0}
        onOpenChange={(open) => {
          // Get still needs the displayed plan after the picker closes.
          setKeepSearching(true);
          setSheet(open);
        }}
        title={d.title}
        detail={sheetDetail}
        kind="tv"
        state={search}
        plan={plan}
        wanted={selArr}
        grabber={grabber}
        confirmReplacements={confirmReplacements}
        watchFirst={watchFirst}
        epLabel={label}
        cells={sheetCells.cells}
        cellsLabel={sheetCells.label}
      />
      <SelectionBar count={tickedArr.length} onClear={clearTicks} summary={tickedOnDisk.length > 0 && `${fileLabel} on disk${files.size && !files.unknown ? `, ${bytes(files.size)}` : ""}`}>
        <Button size="sm" className="shrink-0" disabled={!tickedMissing.length} onClick={() => getNow(tickedMissing)}>
          <Download /> Get missing
        </Button>
        <Button variant="ghost" size="sm" className="shrink-0" disabled={!n} onClick={() => setSheet(true)}>
          <ListChecks /> Pick manually
        </Button>
        {lib && (
          <>
            <Button variant="ghost" size="sm" className="shrink-0" disabled={!tickedOnDisk.length} onClick={() => replace(tickedOnDisk.map((e) => e.id))}>
              <RefreshCw /> Replace
            </Button>
            <Button variant="ghost" size="sm" className="shrink-0" onClick={() => setMonitored(tickedArr, !allMon)}>
              <SameWidth shown={allMon ? "Unmonitor" : "Monitor"} other={allMon ? "Monitor" : "Unmonitor"} />
            </Button>
            <Button variant="ghost" size="sm" className="shrink-0 text-destructive hover:text-destructive" disabled={!tickedOnDisk.length} onClick={() => deleteFiles(tickedArr)}>
              <Trash2 /> Delete
            </Button>
          </>
        )}
      </SelectionBar>
    </>
  );
}

/** "S02E08", "S02E08–E10" for a run in one season, else "3 episodes". */
function episodeRange(eps: EpisodeDetail[]): string {
  if (eps.length === 0) return "";
  const a = eps[0];
  const b = eps[eps.length - 1];
  if (eps.length === 1) return epCode(a.season, a.number);
  const run = eps.every((e, i) => e.season === a.season && e.number === a.number + i);
  return run ? `${epCode(a.season, a.number)}–E${pad(b.number)}` : `${eps.length} episodes`;
}

/** The season's usual file format: "WEBDL-1080p · x265". */
function seasonFormat(eps: EpisodeDetail[]): string {
  const n = new Map<string, number>();
  for (const e of eps) {
    if (!e.file) continue;
    const k = [e.file.quality, e.file.codec].filter(Boolean).join(" · ");
    if (k) n.set(k, (n.get(k) ?? 0) + 1);
  }
  return [...n].sort((x, y) => y[1] - x[1])[0]?.[0] ?? "";
}

/** "S02E08–S02E10" for a sorted list of episode codes. */
function rangeLabel(codes: string[]): string {
  return `${codes[0]}–${codes[codes.length - 1]}`;
}

type MenuParts = { Item: typeof DropdownMenuItem | typeof ContextMenuItem; Label: typeof DropdownMenuLabel | typeof ContextMenuLabel; Sep: typeof DropdownMenuSeparator | typeof ContextMenuSeparator };
const DM: MenuParts = { Item: DropdownMenuItem, Label: DropdownMenuLabel, Sep: DropdownMenuSeparator };
const CM: MenuParts = { Item: ContextMenuItem, Label: ContextMenuLabel, Sep: ContextMenuSeparator };

interface EpisodeRowProps {
  e: EpisodeDetail;
  code: string;
  anime?: boolean;
  st: ReturnType<typeof epState>;
  on: boolean;
  app?: string;
  monitored: boolean;
  setContextId: Dispatch<SetStateAction<number | undefined>>;
  bulk: ReactNode;
  check?: VerifyRecord;
  conversion?: string;
  live?: { progress: number; eta?: string };
  actions: RefObject<{
    toggle: (e: EpisodeDetail, range?: boolean) => void;
    verdict: ReturnType<typeof useVerdictActions>;
    replace: (ids: number[], pick?: boolean) => void;
    getNow: (ids: number[]) => void;
    choose: (ids: number[]) => void;
    episodesDo: (action: EpisodeAction, ids: number[], pending: string) => void;
    deleteFiles: (ids: number[]) => void;
    setMonitored: (ids: number[], on: boolean) => void;
    swallowClick: () => boolean;
  }>;
}

const EpisodeRow = memo(function EpisodeRow(row: EpisodeRowProps) {
  const { e, code, anime, st, on, app, monitored, check, conversion, live, actions, setContextId, bulk } = row;
  return (
    <ContextMenu onOpenChange={(open) => { if (open) setContextId(e.id); }}>
      <ContextMenuTrigger asChild disabled={!e.aired}>
        <div
          data-sel={e.aired ? String(e.id) : undefined}
          onClick={(ev) => {
            if (e.aired && !actions.current.swallowClick()) actions.current.toggle(e, ev.shiftKey);
          }}
          className={cn(
            "group flex h-10 cursor-pointer items-center gap-4 border-b pr-1 pl-2 select-none hover:bg-card max-[380px]:gap-2",
            check && "max-sm:h-auto max-sm:py-1",
            on && "bg-card",
            !e.aired && "cursor-default",
          )}
        >
          <Checkbox checked={on} disabled={!e.aired} tabIndex={-1} aria-label={`Select ${code}`} className="pointer-events-none" />
          <span className="w-8 shrink-0 font-mono text-[12px] text-muted-foreground tabular">
            {e.absolute && anime ? `#${e.absolute}` : `E${pad(e.number)}`}
          </span>
          <div className="min-w-0 flex-1 sm:contents">
            <div className={cn("min-w-0 flex-1 truncate text-[14px]", !e.aired && "text-muted-foreground")}>{e.title}</div>
            {check && <VerdictBadge r={check} className="max-sm:max-w-full max-sm:overflow-hidden" />}
          </div>
          {conversion && (
            <Spec tone="live" className="hidden sm:inline-flex" title="Video conversion">
              {conversion}
            </Spec>
          )}
          <span className="flex items-center gap-2 font-mono text-[12px] whitespace-nowrap text-muted-foreground tabular">
            {st === "have" ? (
              e.file ? bytes(e.file.size) : "on disk"
            ) : st === "live" ? (
              <span className="flex items-center gap-2 text-live">
                {live ? (
                  <>
                    <Bar label="Downloading" value={live.progress} segments={8} className="hidden sm:flex" />
                    {pct(live.progress)}
                    {live.eta && <span className="opacity-60">·</span>}
                    {live.eta}
                  </>
                ) : (
                  "downloading"
                )}
              </span>
            ) : st === "miss" ? (
              <span className="text-miss">missing</span>
            ) : (
              (e.airDate ?? "TBA")
            )}
          </span>
          {app && <MonitorToggle on={monitored} label={code} onToggle={() => actions.current.setMonitored([e.id], !monitored)} />}
          {e.aired ? (
            <RowMenu label={`${code} actions`} className="opacity-0 group-hover:opacity-100 focus-visible:opacity-100 data-[state=open]:opacity-100">
              <EpisodeMenu row={row} parts={DM} />
            </RowMenu>
          ) : (
            <span className="w-8 shrink-0" />
          )}
        </div>
      </ContextMenuTrigger>
      <ContextMenuContent className="w-64" onCloseAutoFocus={() => setContextId((id) => id === e.id ? undefined : id)}>
        {bulk ?? <EpisodeMenu row={row} parts={CM} />}
      </ContextMenuContent>
    </ContextMenu>
  );
});

// One episode's actions, shared by its ⋯ menu and its right-click menu.
function EpisodeMenu({ row, parts: C }: { row: EpisodeRowProps; parts: MenuParts }) {
  const { e, code, check: record, app, monitored, on, actions } = row;
  return (
    <>
      <C.Label className="font-mono text-[11px] font-normal">
        {code}
        {e.file && <span className="mt-1 block break-all text-muted-foreground">{e.file.path}</span>}
      </C.Label>
      {record && (
        <>
          {!probePending(record) && (
            <C.Item onSelect={() => actions.current.verdict.regrab(record)}>
              <RotateCcw /> Re-grab
            </C.Item>
          )}
          {!record.rejected && (
            <C.Item onSelect={() => actions.current.verdict.recheck(record)}>
              <RefreshCw /> Re-check
            </C.Item>
          )}
          {!probePending(record) && (
            <C.Item onSelect={() => actions.current.verdict.keep(record)}>
              <ShieldCheck /> {record.rejected ? "Dismiss" : "Keep anyway"}
            </C.Item>
          )}
          <C.Sep />
        </>
      )}
      {e.hasFile ? (
        <>
          <C.Item onSelect={() => actions.current.replace([e.id])}>
            <RefreshCw /> Replace
          </C.Item>
          <C.Item onSelect={() => actions.current.replace([e.id], true)}>
            <ListChecks /> Replace, pick release manually
          </C.Item>
        </>
      ) : (
        <>
          <C.Item disabled={e.queued} onSelect={() => actions.current.getNow([e.id])}>
            <Download /> Get
          </C.Item>
          <C.Item disabled={e.queued} onSelect={() => actions.current.choose([e.id])}>
            <ListChecks /> Pick release manually
          </C.Item>
        </>
      )}
      {app && (
        <C.Item onSelect={() => actions.current.episodesDo("search", [e.id], `Asking ${app}…`)}>
          <Radar /> {app} search
        </C.Item>
      )}
      <C.Sep />
      <C.Item onSelect={() => actions.current.toggle(e)}>
        <Check /> {on ? "Deselect" : "Select"}
      </C.Item>
      {app && (
        <C.Item onSelect={() => actions.current.setMonitored([e.id], !monitored)}>
          <Bookmark /> {monitored ? "Unmonitor" : "Monitor"}
        </C.Item>
      )}
      {e.hasFile && (
        <>
          <C.Sep />
          <C.Item variant="destructive" onSelect={() => actions.current.deleteFiles([e.id])}>
            <Trash2 /> Delete file
          </C.Item>
        </>
      )}
    </>
  );
}
