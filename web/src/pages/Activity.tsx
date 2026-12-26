import { Ban, ExternalLink, ListChecks, MoreHorizontal, RefreshCw, Trash2 } from "lucide-react";
import { toast } from "sonner";
import { api, type ActivityItem, type VerifyRecord, type WatchJob } from "@/lib/api";
import { autoGet, errText } from "@/lib/actions";
import { bytes, epCode, pct, speed } from "@/lib/format";
import { Link, useRouter } from "@/lib/router";
import { downloadGroups, downloadMessages, statusText } from "@/lib/activity";
import { useStore } from "@/lib/store";
import { cn } from "@/lib/utils";
import { headline, hrefOf, isBlocking, isFlagged } from "@/lib/verify";
import { Button } from "@/components/ui/button";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { useConfirm } from "@/components/Confirm";
import { Bar, Empty, Notice, PageHeader, SectionHead } from "@/components/kit";
import { VerdictActions, VerdictBadge, VerdictChecks } from "@/components/Verdict";

const withPick = (href: string) => `${href}${href.includes("?") ? "&" : "?"}pick=1`;

/**
 * Everything in flight, with the ones that need a decision first. For a
 * stuck or failed download the choices are: pick another release, let roarr
 * pick again, remove it, or remove it and blocklist that release.
 */
export function ActivityPage() {
  const { activity, activityErrors, library, reloadActivity, reloadLibrary, verify } = useStore();
  const confirm = useConfirm();

  const remove = async (item: ActivityItem, blocklist: boolean) => {
    const a = await confirm({
      title: blocklist ? `Remove and blocklist ${item.title}?` : `Remove ${item.title}?`,
      body: (
        <>
          <p>{blocklist ? "The download is removed from the client and this release is blocklisted, so it is never picked again." : "The download is removed from the client."}</p>
          <p className="font-mono text-xs break-all text-foreground/70">{item.release}</p>
        </>
      ),
      confirm: blocklist ? "Remove and blocklist" : "Remove",
      danger: true,
    });
    if (!a) return;
    try {
      await api.removeActivity(item.id, blocklist);
      toast.success(blocklist ? `Removed and blocklisted ${item.title}` : `Removed ${item.title}`);
      reloadActivity();
    } catch (e) {
      toast.error(errText(e));
    }
  };

  // Blocklist the stuck release, then let roarr pick again for the same title.
  const retry = async (item: ActivityItem) => {
    const m = item.href?.match(/^\/(tv|movie)\/(\d+)/);
    if (!m) return;
    const it = library.find((x) => x.kind === m[1] && x.id === +m[2]);
    const replaceNative = item.source === "roarr" ? item.downloadId : undefined;
    if (!replaceNative && (m[1] === "tv" ? !item.episodeIds?.length : !it?.tmdbId)) {
      toast.error("Couldn’t identify the download. Pick a release manually from the menu.");
      return;
    }
    const a = await confirm({
      title: `Try another release for ${[item.title, item.subtitle].filter(Boolean).join(" ")}?`,
      body: <p>Removes and blocklists this download, then roarr picks the next best release.</p>,
      confirm: "Remove and pick again",
      danger: true,
    });
    if (!a) return;
    if (!replaceNative) {
      try {
        await api.removeActivity(item.id, true);
      } catch (e) {
        toast.error(errText(e));
        return;
      }
    }
    const res = await autoGet(
      m[1] === "tv"
        ? { kind: "tv", seriesId: +m[2], episodeIds: item.episodeIds, replaceNative }
        : { kind: "movie", movies: it?.tmdbId ? [it.tmdbId] : undefined, replaceNative },
      item.title,
    );
    reloadActivity();
    if (res) setTimeout(() => reloadLibrary(), 1500);
  };

  const { attention, rest, done, recOf, needs } = downloadGroups(activity, verify);

  return (
    <div className="space-y-8">
      <PageHeader title="Downloads" />

      {Object.entries(activityErrors).map(([k, v]) => (
        <Notice key={k} tone="bad">
          <b className="capitalize">{k}</b>: {v}
        </Notice>
      ))}

      {activity.length === 0 && done.length === 0 && <Empty>Nothing downloading.</Empty>}

      {needs > 0 && (
        <section>
          <SectionHead title="Action needed" className="mb-2" />
          {attention.map((a) => (
            <Row key={a.id} a={a} rec={recOf(a)} attention onRemove={(b) => remove(a, b)} onRetry={() => retry(a)} />
          ))}
          {done.map((r) => (
            <CheckRow key={r.hash} r={r} />
          ))}
        </section>
      )}

      {rest.length > 0 && (
        <section>
          <SectionHead title="In flight" className="mb-2" />
          {rest.map((a) => (
            <Row key={a.id} a={a} rec={recOf(a)} onRemove={(b) => remove(a, b)} onRetry={() => retry(a)} />
          ))}
        </section>
      )}
    </div>
  );
}

function Row({ a, rec, attention, onRemove, onRetry }: { a: ActivityItem; rec?: VerifyRecord; attention?: boolean; onRemove: (blocklist: boolean) => void; onRetry: () => void }) {
  const { navigate } = useRouter();
  // A failed check decides the row: its reasons and actions replace the
  // generic stuck-download ones.
  const failed = !!rec && isBlocking(rec);
  const label = [a.title, a.subtitle].filter(Boolean).join(" ");
  const status = failed ? (rec.rejected ? "Replacement failed" : "Failed check") : statusText(a.status);
  const title = a.href ? (
    <Link to={a.href} title={a.release} className="rounded-[2px] outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring/60">
      {a.title}
    </Link>
  ) : (
    a.title
  );
  const menu = (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button variant="ghost" size="icon-sm" className="text-muted-foreground" aria-label={`More for ${label}`}>
          <MoreHorizontal />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-60">
        {a.href && (
          <DropdownMenuItem onSelect={() => navigate(a.href!)}>
            <ExternalLink /> Open title
          </DropdownMenuItem>
        )}
        {a.href && (
          <DropdownMenuItem onSelect={() => navigate(withPick(a.href!))}>
            <ListChecks /> Pick release manually
          </DropdownMenuItem>
        )}
        {a.href && !attention && a.status !== "replacing" && (
          <DropdownMenuItem onSelect={onRetry}>
            <RefreshCw /> Blocklist and pick again
          </DropdownMenuItem>
        )}
        <DropdownMenuSeparator />
        <DropdownMenuItem onSelect={() => onRemove(false)}>
          <Trash2 /> Remove
        </DropdownMenuItem>
        <DropdownMenuItem variant="destructive" onSelect={() => onRemove(true)}>
          <Ban /> Remove and blocklist
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  );

  return (
    <div className={cn(
      "grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 gap-y-3 border-t py-4 md:gap-x-5",
      attention ? "md:grid-cols-[minmax(0,1fr)_fit-content(55%)_auto]" : "md:grid-cols-[minmax(0,1fr)_minmax(200px,280px)_auto]",
    )}>
      <div className="min-w-0 wrap-anywhere">
        <div className="flex flex-wrap items-baseline gap-x-2 gap-y-1">
          <span className="text-sm font-medium">{title}</span>
          {a.subtitle && <span className="font-mono text-xs text-muted-foreground">{a.subtitle}</span>}
          {status && <span className={cn("text-xs", attention ? "text-bad" : "text-muted-foreground")}>{status}</span>}
          {rec && isFlagged(rec) && !failed && <VerdictBadge r={rec} />}
        </div>
        {failed ? (
          <VerdictChecks r={rec} className="mt-2" />
        ) : (
          downloadMessages(a).map((m) => (
            <p key={m} className="mt-1 max-w-[72ch] text-[13px] leading-5 text-muted-foreground">{m}</p>
          ))
        )}
        {a.watch && <WatchStrip w={a.watch} />}
      </div>
      {attention ? (
        <div className="col-span-2 md:col-span-1">
          {failed ? (
            <VerdictActions r={rec} />
          ) : a.href ? (
            <Button size="sm" variant="outline" onClick={onRetry} aria-label={`Try another release for ${label}`}>
              Try another release
            </Button>
          ) : (
            <Button size="sm" variant="outline" onClick={() => onRemove(false)}>Remove download</Button>
          )}
        </div>
      ) : a.status !== "replacing" && (
        <div className={cn("col-span-2 font-mono text-[12px] tabular md:col-span-1", a.status === "importing" ? "text-have" : a.status === "paused" ? "text-muted-foreground" : "text-live")}>
          <div className="mb-2 flex justify-end gap-2">
            {[pct(a.progress), a.speed ? speed(a.speed) : a.status === "queued" ? "waiting" : null, a.eta && a.status === "downloading" ? a.eta : null, a.size > 0 ? bytes(a.size) : null]
              .filter(Boolean)
              .map((x, i) => (
                <span key={i} className="whitespace-nowrap">
                  {i > 0 && <span className="mr-2 opacity-60">·</span>}
                  {x}
                </span>
              ))}
          </div>
          <Bar label={a.title} value={a.progress} segments={32} stretch tone={a.status === "importing" ? "have" : "live"} />
        </div>
      )}
      <div className="col-start-2 row-start-1 self-start md:col-start-3 md:self-center">{menu}</div>
    </div>
  );
}

/** A finished download that failed its check: same row shape, verdict actions. */
function CheckRow({ r }: { r: VerifyRecord }) {
  const href = hrefOf(r);
  return (
    <div className="flex flex-col gap-3 border-t py-4 lg:flex-row lg:items-center lg:pr-13">
      <div className="min-w-0 flex-1 wrap-anywhere">
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
          <span className="text-[14px] font-medium" title={r.release}>
            {href ? (
              <Link to={href} className="rounded-[2px] outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring/60">
                {r.title}
              </Link>
            ) : (
              r.title
            )}
          </span>
          <span className="text-[12px] text-bad" title={headline(r)}>
            {r.rejected ? "Replacement failed" : "Failed check"}
          </span>
        </div>
        <VerdictChecks r={r} className="mt-2" />
      </div>
      <VerdictActions r={r} />
    </div>
  );
}

function WatchStrip({ w }: { w: WatchJob }) {
  const files = w.files ?? [];
  const total = files.filter((f) => !f.skipped).length;
  if (total < 2) return null;
  const focus = files.find((f) => !f.skipped && f.progress < 1);
  const imported = files.filter((f) => f.imported).length;
  return (
    <details className="mt-1">
      <summary className="w-fit cursor-pointer text-xs text-muted-foreground hover:text-foreground">
        {imported} of {total} imported
      </summary>
      <div className="mt-2 flex flex-wrap gap-2">
        {files.map((f) => {
          const isFocus = focus?.index === f.index;
          return (
            <span
              key={f.index}
              title={f.error ?? f.name}
              className={cn(
                "grid h-5 min-w-8 place-items-center rounded-[2px] bg-unlit px-1 font-mono text-[10px] text-muted-foreground",
                f.imported && "bg-have text-black/80",
                isFocus && "bg-live text-black/80",
                f.skipped && "line-through opacity-50",
                f.error && "bg-bad text-black/80",
              )}
            >
              {epCode(f.season, f.episode)}
            </span>
          );
        })}
      </div>
    </details>
  );
}
