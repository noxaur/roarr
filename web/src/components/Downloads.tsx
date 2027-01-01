import { memo, useCallback } from "react";
import { Ban, Copy, ExternalLink, ListChecks, Trash2 } from "lucide-react";
import { toast } from "sonner";
import { api, type ActivityItem, type VerifyRecord } from "@/lib/api";
import { errText, withPick } from "@/lib/actions";
import { copyText } from "@/lib/copy";
import { bytes, pct, speed } from "@/lib/format";
import { Link, useRouter } from "@/lib/router";
import { downloadGroups, downloadMessages, sameCheck, statusText } from "@/lib/activity";
import { needsYou, useActivity, useStore } from "@/lib/store";
import { cn } from "@/lib/utils";
import { headline, hrefOf, isBlocking, tag } from "@/lib/verify";
import { ContextMenu, ContextMenuContent, ContextMenuItem, ContextMenuLabel, ContextMenuSeparator, ContextMenuTrigger } from "@/components/ui/context-menu";
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Bar } from "./kit";
import { useConfirm } from "./Confirm";
import { VerdictActions } from "./Verdict";

/** Live download speed of everything in flight, for the nav and drawer. */
export function totalSpeed(activity: ActivityItem[]): number {
  return activity.reduce((n, a) => n + (a.speed ?? 0), 0);
}

export function useRemoveDownload() {
  const confirm = useConfirm();
  const { reloadActivity } = useStore();

  return useCallback(async (item: ActivityItem, blocklist: boolean) => {
    const a = await confirm({
      title: blocklist ? `Remove and blocklist ${item.title}?` : `Remove ${item.title}?`,
      body: (
        <>
          <p>{blocklist ? "The download is removed from the client and this release is blocklisted." : "The download is removed from the client."}</p>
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
  }, [confirm, reloadActivity]);
}

/** The quick downloads panel (D). Right-click a download for more. */
export function DownloadsDrawer({ open, onOpenChange }: { open: boolean; onOpenChange: (o: boolean) => void }) {
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent data-downloads className="w-full gap-0 p-0 sm:max-w-[400px]">
        <DrawerContents onOpenChange={onOpenChange} />
      </SheetContent>
    </Sheet>
  );
}

function DrawerContents({ onOpenChange }: { onOpenChange: (open: boolean) => void }) {
  const { verify } = useStore();
  const { activity } = useActivity();
  const { navigate } = useRouter();
  const remove = useRemoveDownload();
  const total = totalSpeed(activity);
  const { attention, rest, done, recOf, needs } = downloadGroups(activity, verify);

  const go = useCallback((href: string) => {
    onOpenChange(false);
    navigate(href);
  }, [navigate, onOpenChange]);

  const row = (a: ActivityItem) => <DownloadCard key={a.id} a={a} check={recOf(a)} go={go} remove={remove} />;

  return (
    <>
      <SheetHeader className="border-b px-4 py-4">
        <SheetTitle className="text-[14px] font-medium">Downloads</SheetTitle>
        <SheetDescription className="font-mono text-[12px]">{total ? speed(total) : "idle"}</SheetDescription>
      </SheetHeader>
      <div className="flex-1 space-y-2 overflow-y-auto p-3">
        {activity.length === 0 && done.length === 0 && <div className="px-3 py-16 text-center text-[13px] text-muted-foreground">Nothing in flight.</div>}
        {needs > 0 && <div className="label-caps px-1 pt-1">Action needed</div>}
        {attention.map(row)}
        {done.map((r) => <CheckCard key={r.hash} r={r} go={go} />)}
        {needs > 0 && rest.length > 0 && <div className="label-caps px-1 pt-3">In flight</div>}
        {rest.map(row)}
      </div>
      <div className="flex items-center justify-end border-t px-4 py-3 text-[12px] text-muted-foreground">
        <Link to="/downloads" onClick={() => onOpenChange(false)} className="font-medium text-foreground hover:underline">
          All downloads
        </Link>
      </div>
    </>
  );
}

const CheckCard = memo(function CheckCard({ r, go }: { r: VerifyRecord; go: (href: string) => void }) {
  const href = hrefOf(r);
  return (
    <div className="rounded-[2px] bg-card p-3">
      <div className="flex items-baseline gap-2">
        <span className="min-w-0 flex-1 truncate text-[13px] font-medium">
          {href ? (
            <button onClick={() => go(href)} className="cursor-pointer hover:underline">
              {r.title}
            </button>
          ) : (
            r.title
          )}
        </span>
        <span className="font-mono text-[11px] text-bad">{tag(r)}</span>
      </div>
      <div className="mt-2 text-[12px] leading-snug text-bad">{headline(r)}</div>
      <VerdictActions r={r} size="xs" className="mt-3" />
    </div>
  );
}, (prev, next) => prev.go === next.go && sameCheck(prev.r, next.r));

interface DownloadCardProps {
  a: ActivityItem;
  check?: VerifyRecord;
  go: (href: string) => void;
  remove: (item: ActivityItem, blocklist: boolean) => void;
}

const DownloadCard = memo(function DownloadCard({ a, check, go, remove }: DownloadCardProps) {
  const rec = check && isBlocking(check) ? check : undefined;
  const bad = needsYou(a) || !!rec;
  return (
    <ContextMenu>
      <ContextMenuTrigger asChild>
        <div className="rounded-[2px] bg-card p-3">
          <div className="flex items-baseline gap-2">
            <span className="min-w-0 flex-1 truncate text-[13px] font-medium">
              {a.title}
              {a.subtitle && <span className="font-mono text-[12px] font-normal text-muted-foreground"> {a.subtitle}</span>}
            </span>
            <span className={cn("font-mono text-[11px]", bad ? "text-bad" : a.status === "downloading" ? "text-live" : "text-muted-foreground")}>
              {rec ? tag(rec) : statusText(a.status) || "Downloading"}
            </span>
          </div>
          {!bad && a.status !== "replacing" && (
            <>
              <Bar label={a.title} className="mt-3" value={a.progress} segments={24} stretch tone="live" />
              <div className="meta mt-2 flex justify-between font-mono tabular">
                <span>{pct(a.progress)} of {bytes(a.size)}</span>
                <span>{[speed(a.speed), a.eta].filter(Boolean).join(", ")}</span>
              </div>
            </>
          )}
          {!rec && downloadMessages(a).map((m) => (
            <p key={m} className="mt-2 text-xs wrap-anywhere text-muted-foreground">{m}</p>
          ))}
          {rec && (
            <>
              <div className="mt-2 text-[12px] leading-snug text-bad">{headline(rec)}</div>
              <VerdictActions r={rec} size="xs" className="mt-3" />
            </>
          )}
          {bad && !rec && a.href && (
            <button onClick={() => go(withPick(a.href!))} className="mt-2 inline-flex cursor-pointer items-center gap-2 text-[12px] font-medium underline-offset-4 hover:underline">
              Pick release manually
            </button>
          )}
        </div>
      </ContextMenuTrigger>
      <ContextMenuContent className="w-60">
        <ContextMenuLabel className="truncate text-xs font-normal text-muted-foreground">{a.title}</ContextMenuLabel>
        {a.href && (
          <ContextMenuItem onSelect={() => go(a.href!)}>
            <ExternalLink /> Open title
          </ContextMenuItem>
        )}
        {a.href && (
          <ContextMenuItem onSelect={() => go(withPick(a.href!))}>
            <ListChecks /> Pick release manually
          </ContextMenuItem>
        )}
        <ContextMenuItem onSelect={() => copyText(a.release, "Copied release name")}>
          <Copy /> Copy release name
        </ContextMenuItem>
        <ContextMenuSeparator />
        <ContextMenuItem onSelect={() => remove(a, false)}>
          <Trash2 /> Remove
        </ContextMenuItem>
        <ContextMenuItem variant="destructive" onSelect={() => remove(a, true)}>
          <Ban /> Remove and blocklist
        </ContextMenuItem>
      </ContextMenuContent>
    </ContextMenu>
  );
}, (prev, next) => prev.a === next.a && prev.go === next.go &&
  prev.remove === next.remove && sameCheck(prev.check, next.check));
