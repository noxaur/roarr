import { toast } from "sonner";
import { discoverHref } from "./rank";
import { api, type AutoResult, type GrabResult } from "./api";

export type AutoBody = Parameters<typeof api.auto>[0] & { replaceNative?: { hash: string; href: string } };

const checkDownloads = { message: "Check the download queue before trying again", action: { label: "Downloads", onClick: () => location.assign("/downloads") } };

export function grabFailure(result: GrabResult, review: () => void) {
  if (result.retryable) return { message: "Couldn’t grab a release", action: { label: "Pick manually", onClick: review } };
  return checkDownloads;
}

/**
 * Lets roarr pick and grab the best releases, with one toast that follows
 * the request from "searching" to the outcome. Resolves to the result, or
 * null when no grab could be confirmed.
 */
export async function autoGet(body: AutoBody, what: string, recovery?: { review: () => void; retry: () => void }): Promise<AutoResult | null> {
  const id = toast.loading(`Finding the best release for ${what}…`);
  try {
    const res = body.replaceNative ? await api.replaceNative(body.replaceNative.hash) : await api.auto(body);
    const grabs = res.grabs ?? [];
    const unconfirmed = grabs.find((g) => g.result.unconfirmed);
    if (unconfirmed) {
      const { message, action } = checkDownloads;
      toast.warning(message, { id, action, description: unconfirmed.result.message, duration: 12000 });
      return null;
    }
    const ok = grabs.filter((g) => g.result.ok);
    const missing = res.missing?.length ?? 0;
    if (ok.length && !missing) {
      toast.success(res.message, { id });
    } else if (!grabs.length && !missing) {
      toast.info(res.message, { id });
    } else {
      const libraryId = body.seriesId;
      const href = body.replaceNative?.href ?? discoverHref({ ...body, title: what, tmdbId: body.movies?.[0] ?? body.tmdbId, inLibrary: !!libraryId, libraryId });
      const review = recovery?.review ?? (() => location.assign(href + (href.includes("?") ? "&" : "?") + "pick=1"));
      const action = res.rejected
        ? { label: "Review", onClick: review }
        : !recovery
          ? { label: "Open title", onClick: () => location.assign(href) }
          : res.indexerErrors
            ? { label: "Retry search", onClick: recovery.retry }
            : undefined;
      const failure = grabs.find((g) => !g.result.ok && !g.result.retryable) ?? (!ok.length ? grabs.find((g) => !g.result.ok) : undefined);
      const next = failure && grabFailure(failure.result, review);
      const sent = ok.reduce((n, g) => n + g.fills, 0);
      const notify = ok.length ? toast.warning : toast.error;
      notify(sent ? `Sent ${sent} of ${sent + missing} for ${what}` : next?.message ?? res.message, {
        id,
        duration: 12000,
        action: next?.action ?? action,
        description: (
          <div>
            {sent ? next?.message ?? "No suitable release for the rest." : what}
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
    return ok.length ? res : null;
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
