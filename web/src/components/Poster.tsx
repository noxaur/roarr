import { useState, type ReactNode } from "react";
import { LayoutGrid, List } from "lucide-react";
import { Segmented } from "./ui/segmented";
import { cn } from "@/lib/utils";

type View = "grid" | "list";

export function ViewToggle({ view, onChange, shortcuts }: { view: View; onChange: (v: View) => void; shortcuts?: boolean }) {
  return (
    <Segmented
      label="View"
      size="sm"
      className="h-8"
      value={view}
      onChange={onChange}
      options={[
        ["grid", <LayoutGrid key="g" className="size-4" />, shortcuts ? "Grid (V)" : "Grid"],
        ["list", <List key="l" className="size-4" />, shortcuts ? "List (V)" : "List"],
      ]}
    />
  );
}

export function PosterShelf({ min, selecting, children }: { min?: number; selecting?: boolean; children: ReactNode }) {
  return (
    <div
      className={min ? cn("grid gap-x-6 gap-y-8", selecting && "[&_[data-tick]]:opacity-100") : "border-t"}
      style={min ? { gridTemplateColumns: `repeat(auto-fill, minmax(min(${min}px, 42vw), 1fr))` } : undefined}
    >
      {!min && (
        <div aria-hidden className="meta hidden h-9 grid-cols-[minmax(0,1fr)_80px_60px_200px_100px_148px] items-center gap-4 border-b px-3 sm:grid">
          <span>Title</span>
          <span>Type</span>
          <span>Year</span>
          <span>Have</span>
          <span>Size</span>
          <span>Status</span>
        </div>
      )}
      {children}
    </div>
  );
}

// When there is no artwork we print the title small, like a label on a tape
// spine, on a quiet dark tone (--spine-N in styles.css) instead of showing a
// broken image. The tone is stable per title. The label sits 24 px up so
// that a download bar (bottom 8 px) never covers it; the select box and the
// pin keep the top corners.
const SPINES = 9;

function hash(s: string): number {
  let h = 7;
  for (let i = 0; i < s.length; i++) h = (h * 31 + s.charCodeAt(i)) >>> 0;
  return h;
}

export function PosterImg({ src, title, className }: { src?: string; title: string; className?: string }) {
  const [failed, setFailed] = useState<string>();
  if (src && src !== failed)
    return <img src={src} alt="" loading="lazy" decoding="async" onError={() => setFailed(src)} className={cn("size-full object-cover", className)} />;
  return (
    <div
      aria-hidden
      className={cn("@container relative flex size-full flex-col justify-end overflow-hidden p-2 pb-6 text-foreground/85", className)}
      style={{ background: `var(--spine-${(hash(title) % SPINES) + 1})` }}
    >
      <span data-title={title} className="line-clamp-2 text-[8px] leading-3 font-semibold tracking-[0.08em] uppercase before:content-[attr(data-title)] @max-[60px]:hidden" />
    </div>
  );
}

export function Thumb({ src, title, className }: { src?: string; title: string; className?: string }) {
  return (
    <div className={cn("aspect-[2/3] w-12 shrink-0 overflow-hidden rounded-[2px] bg-muted", className)}>
      <PosterImg src={src} title={title} />
    </div>
  );
}
