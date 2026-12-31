import { toast } from "sonner";
import { discoverHref } from "./rank";
import { api, type GrabResult } from "./api";

export type AutoBody = Parameters<typeof api.auto>[0] & { replaceNative?: { hash: string; href: string } };
type AutoProgress = { complete: boolean; sent: number; confirmed: GrabResult };

export const withPick = (href: string) => `${href}${href.includes("?") ? "&" : "?"}pick=1`;

const checkDownloads = { message: "Check the download queue before trying again", action: { label: "Downloads", onClick: () => location.assign("/downloads") } };

export function grabFailure(result: GrabResult, review: () => void) {
  if (result.retryable) return { message: "Couldn’t grab a release", action: { label: "Pick manually", onClick: review } };
  if (result.rejections?.length) return { message: "Release declined", action: { label: "Review", onClick: review } };
  return checkDownloads;
}

export function grabWarnings(results: GrabResult[]) {
  return [...new Set(results.map((r) => r.unconfirmed ? r.message : r.warning).filter(Boolean))].join(" ");
}

/** Returns the first confirmed grab for navigation, or null if none was confirmed. */
export async function autoGet(body: AutoBody, what: string, recovery?: { review: () => void; retry: () => void }): Promise<AutoProgress | null> {
  const id = toast.loading(`Finding the best release for ${what}…`);
  try {
    const res = body.replaceNative ? await api.replaceNative(body.replaceNative.hash) : await api.auto(body);
    const grabs = res.grabs ?? [];
    const ok = grabs.filter((g) => g.result.ok && !g.result.unconfirmed);
    const unconfirmed = grabs.filter((g) => g.result.unconfirmed);
    const warnings = grabWarnings(grabs.map((g) => g.result));
    const missing = res.missing?.length ?? 0;
    const sent = ok.reduce((n, g) => n + g.fills, 0);
    // Auto can skip queued or owned targets without listing them as missing.
    const requested = body.episodeIds ?? body.movies;
    const pending = unconfirmed.reduce((n, g) => n + g.fills, 0);
    const total = Math.max(sent + pending + missing, requested ? new Set(requested).size : 0);
    const progress = ok.length ? { complete: sent === total && !unconfirmed.length, sent, confirmed: ok[0].result } : null;
    if (unconfirmed.length) {
      const { message, action } = checkDownloads;
      const title = sent ? `Sent ${sent} of ${total} for ${what}. ${message}` : message;
      toast.warning(title, { id, action, description: warnings, duration: 12000 });
      return progress;
    }
    if (progress?.complete) {
      if (warnings) toast.warning(res.message, { id, duration: 12000 });
      else toast.success(res.message, { id });
    } else if (!grabs.length && !missing) {
      toast.info(res.message, { id });
    } else {
      const libraryId = body.seriesId;
      const href = body.replaceNative?.href ?? discoverHref({ ...body, title: what, tmdbId: body.movies?.[0] ?? body.tmdbId, inLibrary: !!libraryId, libraryId });
      const review = recovery?.review ?? (() => location.assign(withPick(href)));
      const action = res.rejected
        ? { label: "Review", onClick: review }
        : !recovery
          ? { label: "Open title", onClick: () => location.assign(href) }
          : res.indexerErrors
            ? { label: "Retry search", onClick: recovery.retry }
            : undefined;
      const failure = grabs.find((g) => !g.result.ok && !g.result.retryable) ?? (!ok.length ? grabs.find((g) => !g.result.ok) : undefined);
      const next = failure && grabFailure(failure.result, review);
      const notify = ok.length ? toast.warning : toast.error;
      notify(sent ? `Sent ${sent} of ${total} for ${what}` : next?.message ?? res.message, {
        id,
        duration: 12000,
        action: next?.action ?? action,
        description: (
          <div>
            {sent ? next?.message ?? (missing ? "No suitable release for the rest." : "The rest may already be on disk or in the queue.") : what}
            {warnings && <p>{warnings}</p>}
            {!next && !action && <p>Try again when new releases are available.</p>}
            {grabs.length > 0 && (
              <details className="mt-1 max-h-40 overflow-auto">
                <summary className="cursor-pointer">Details</summary>
                {grabs.map((g, i) => (
                  <div key={i} className="break-all font-mono text-[11px]">
                    {g.result.ok ? "✓" : "✕"} {g.release}
                    {!g.result.ok && ` · ${g.error || g.result.rejections?.join(", ") || g.result.message}`}
                  </div>
                ))}
              </details>
            )}
          </div>
        ),
      });
    }
    return progress;
  } catch (e) {
    toast.error(`Couldn’t get ${what}`, { id, description: errText(e), action: checkDownloads.action });
    return null;
  }
}

export const errText = (e: unknown) => (e instanceof Error ? e.message : String(e));

/**
 * Runs a library change with one toast that follows it. Resolves true when
 * it worked.
 */
export async function run(pending: string, f: () => Promise<{ message?: string } | unknown>, done?: string): Promise<boolean> {
  const id = toast.loading(pending);
  try {
    const res = (await f()) as { message?: string } | undefined;
    toast.success(done ?? res?.message ?? "Done", { id });
    return true;
  } catch (e) {
    toast.error(errText(e), { id });
    return false;
  }
}
