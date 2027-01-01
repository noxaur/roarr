import { useEffect, useState } from "react";
import { Download } from "lucide-react";
import { toast } from "sonner";
import { api, type AppStatus, type RequestItem } from "@/lib/api";
import { autoGet, errText } from "@/lib/actions";
import { discoverHref } from "@/lib/rank";
import { ago } from "@/lib/format";
import { Link } from "@/lib/router";
import { useStore } from "@/lib/store";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Empty, Notice, PageHeader, Spinner, State } from "@/components/kit";
import { Thumb } from "@/components/Poster";

const FILTERS = [
  ["pending", "Waiting"],
  ["approved", "Approved"],
  ["all", "All"],
] as const;
type Filter = (typeof FILTERS)[number][0];
type Inbox = Awaited<ReturnType<typeof api.requests>> & { statusAtLoad: AppStatus | null; revision: number };
interface Page {
  filter: Filter;
  revision: number;
  inbox?: Inbox;
  error?: { message: string; revision: number };
}

export function RequestsPage() {
  const { reloadActivity, reloadLibrary, appStatus } = useStore();
  const [{ filter, revision, inbox, error }, setPage] = useState<Page>({ filter: "pending", revision: 0 });
  const retrying = error && error.revision < revision;
  const { items, configured = true } = inbox ?? {};
  // Only a status message received since this load began supersedes the list.
  const autoFetch = appStatus && appStatus !== inbox?.statusAtLoad ? appStatus.seerrAutoFetch : inbox?.autoFetch;
  const [busy, setBusy] = useState<Record<number, string>>({});

  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    api.requests(filter, signal).then(
      (data) => {
        const inbox = { ...data, statusAtLoad: appStatus, revision };
        if (!signal.aborted) setPage((p) => p.revision === revision ? { filter, revision, inbox } : p);
      },
      (e) => {
        if (signal.aborted && e?.name === "AbortError") return;
        const error = { message: errText(e) || "Couldn’t load requests.", revision };
        const active = !signal.aborted;
        setPage((p) => {
          // Another decision may have started a reload without replacing the stale rows yet.
          if (active && p.revision === revision) return { ...p, error };
          if (p.inbox && p.inbox.revision < revision && !p.error) return { ...p, error };
          return p;
        });
      },
    );
    return () => controller.abort();
  }, [filter, revision]);

  const act = async (r: RequestItem, action: "approve" | "decline" | "get") => {
    setBusy((b) => ({ ...b, [r.id]: action }));
    try {
      await api.requestAction(r.id, action === "decline" ? "decline" : "approve");
      const status = action === "decline" ? "declined" : "approved";
      setPage(({ filter, revision, inbox, error }) => ({
        filter, revision: revision + 1, error,
        inbox: inbox && {
          ...inbox,
          items: filter === "all" || filter === status
            ? inbox.items.map((item) => item.id === r.id ? { ...item, status } : item)
            : inbox.items.filter((item) => item.id !== r.id),
        },
      }));
      if (action === "get") {
        const res = await autoGet(
          r.kind === "movie"
            ? { kind: "movie", movies: [r.tmdbId] }
            : { kind: "tv", seriesId: r.inLibrary ? r.libraryId : 0, tvdbId: r.tvdbId, tmdbId: r.tmdbId, seasons: r.seasons },
          r.title,
        );
        if (res) {
          reloadActivity();
          setTimeout(() => reloadLibrary(), 1200);
        }
      } else toast.success(`${action === "approve" ? "Approved" : "Declined"} ${r.title}`);
    } catch (e) {
      toast.error(errText(e));
    } finally {
      setBusy((b) => {
        const n = { ...b };
        delete n[r.id];
        return n;
      });
    }
  };

  return (
    <Tabs value={filter} onValueChange={(v) => setPage((p) => ({ filter: v as Filter, revision: p.revision + 1 }))} className="gap-0">
      <PageHeader title="Requests">
        <TabsList>
          {FILTERS.map(([v, name]) => (
            <TabsTrigger key={v} value={v} className="flex-none">
              {name}
            </TabsTrigger>
          ))}
        </TabsList>
      </PageHeader>

      {/* One panel for every filter: the tabs only change what it lists. */}
      <TabsContent value={filter} className="mt-10 space-y-10">

        {!configured && <Notice>Seerr is not connected. Admin, Connections.</Notice>}
        {error && (
          <Notice className="sticky top-14 z-10 md:top-2">
            <div className="flex items-center justify-between gap-3">
              <span>{error.message}</span>
              <Button variant="outline" size="sm" disabled={retrying} onClick={() => setPage((p) => ({ ...p, revision: p.revision + 1 }))}>
                {retrying && <Spinner />} Retry
              </Button>
            </div>
          </Notice>
        )}

        {!items && !error && (
          <div className="space-y-3">
            {[0, 1, 2].map((i) => (
              <Skeleton key={i} className="h-20 rounded-xl" />
            ))}
          </div>
        )}
        {configured && items && items.length === 0 && <Empty>{filter === "pending" ? "No pending requests." : "No requests."}</Empty>}

        {items && items.length > 0 && (
          <section>
            {items.map((r) => {
              const pending = r.status === "pending";
              const canGet = !r.is4k && (r.kind === "movie" ? !!r.tmdbId : !!r.seasons?.length && !!(r.tmdbId || r.tvdbId || r.libraryId));
              const b = busy[r.id];
              const disabled = !!b || !!error;
              return (
                <div key={r.id} className="grid grid-cols-[40px_minmax(0,1fr)] items-center gap-x-4 gap-y-3 border-t py-3 sm:grid-cols-[44px_minmax(0,1fr)_auto] sm:gap-x-5">
                  <Thumb src={r.poster} title={r.title} className="w-10 sm:w-11" />
                  <div className="min-w-0">
                    <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
                      <Link to={discoverHref(r)} className="text-[14px] font-medium hover:underline">
                        {r.title}
                      </Link>
                      <span className="meta">{[r.kind === "tv" ? "Show" : "Movie", r.is4k && "4K", r.year, r.seasons?.length ? `Season ${r.seasons.join(", ")}` : null].filter(Boolean).join(", ")}</span>
                      {!pending && <State tone={r.status === "declined" ? "bad" : "have"}>{r.status}</State>}
                      {r.available === "available" && <State tone="have">Available</State>}
                      {r.available === "partial" && <State tone="live">Partly available</State>}
                    </div>
                    {r.is4k && r.available !== "available" && <p className="meta mt-1">roarr can’t fetch a separate 4K edition.</p>}
                    <div className="meta mt-1">
                      {r.requestedBy}, {ago(r.createdAt)}
                    </div>
                  </div>
                  <div className="col-span-2 flex flex-wrap justify-end gap-2 sm:col-span-1">
                    {pending ? (
                      <>
                        <Button variant="ghost" size="sm" disabled={disabled} onClick={() => act(r, "decline")}>
                          {b === "decline" && <Spinner />} Decline
                        </Button>
                        {autoFetch !== false || !canGet ? (
                          <Button size="sm" disabled={disabled} onClick={() => act(r, "approve")}>
                            {b === "approve" && <Spinner />} Approve{autoFetch && canGet ? " and get" : ""}
                          </Button>
                        ) : (
                          <>
                            <Button variant="outline" size="sm" disabled={disabled} onClick={() => act(r, "approve")}>
                              {b === "approve" && <Spinner />} Approve only
                            </Button>
                            <Button size="sm" disabled={disabled} onClick={() => act(r, "get")}>
                              {b === "get" ? <Spinner /> : <Download />} Approve and get
                            </Button>
                          </>
                        )}
                      </>
                    ) : (
                      <Button asChild variant="outline" size="sm">
                        <Link to={discoverHref(r)}>Open</Link>
                      </Button>
                    )}
                  </div>
                </div>
              );
            })}
          </section>
        )}
      </TabsContent>
    </Tabs>
  );
}
