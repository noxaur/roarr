import { ArrowDownToLine, Clapperboard, Inbox, Library, Tv, Wrench, ChevronDown, Keyboard, LogOut, Search } from "lucide-react";
import { toast } from "sonner";
import { api } from "@/lib/api";
import { speed } from "@/lib/format";
import { Link, useRouter } from "@/lib/router";
import { useShell } from "@/lib/shell";
import { forgetLocalCopy, isActive, problemCount, useActivity, useStore } from "@/lib/store";
import { cn } from "@/lib/utils";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuSeparator, DropdownMenuShortcut, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { Button } from "./ui/button";
import { totalSpeed } from "./Downloads";
import { Bar } from "./kit";
import { Mark } from "./Mark";

/** The mark, then the name in Inter Black. */
export function Wordmark({ className, markClassName }: { className?: string; markClassName?: string }) {
  return (
    <span className={cn("display inline-flex items-center gap-2 text-[22px] leading-none text-paper", className)}>
      <Mark className={cn("size-6", markClassName)} />
      roarr
    </span>
  );
}

export const isDownloadsPath = (p: string) => p === "/downloads" || p === "/activity";
export const isAdminPath = (p: string) => p === "/admin" || p === "/settings";
export const isShowsPath = (p: string) => p === "/shows" || p.startsWith("/tv");
export const isMoviesPath = (p: string) => p === "/movies" || p.startsWith("/movie/");

const icons = { Library, Shows: Tv, Movies: Clapperboard, Downloads: ArrowDownToLine, Requests: Inbox, Admin: Wrench };

function Item({ to, active, section, count = 0, mobile = false }: { mobile?: boolean; to: string; active: boolean; section: keyof typeof icons; count?: number }) {
  const Icon = icons[section];
  return (
    <Link
      to={to}
      aria-current={active ? "page" : undefined}
      className={cn(
        "group relative flex flex-col items-center gap-1 rounded-sm text-muted-foreground transition-colors duration-75 outline-none hover:text-foreground focus-visible:text-foreground focus-visible:ring-2 focus-visible:ring-ring aria-[current=page]:font-medium aria-[current=page]:text-paper",
        mobile ? "flex-1 py-2 text-[11px]" : "shrink-0 py-1 text-xs",
      )}
    >
      {mobile && active && <i aria-hidden className="absolute inset-x-6 top-0 h-1 bg-paper" />}
      <span className={cn("grid place-items-center", mobile ? "h-6" : "h-9 w-16 rounded-xl group-aria-[current=page]:bg-accent")}>
        <Icon aria-hidden className="size-5 md:size-6" />
      </span>
      {section}
      {count > 0 && (
        <span className={cn("absolute rounded-full px-1 text-center font-mono text-ink", mobile ? "top-1 left-1/2 ml-3 min-w-4 text-[10px] leading-4" : "top-0 right-1 min-w-5 text-[11px] leading-5", section === "Downloads" ? "bg-bad" : "bg-miss")}>
          {count}
        </span>
      )}
    </Link>
  );
}

export function Nav({ authMode }: { authMode: string }) {
  const { path } = useRouter();
  const { verify, pendingRequests } = useStore();
  const { activity } = useActivity();
  const { openSearch, toggleDownloads } = useShell();
  const active = activity.filter(isActive);
  const problems = problemCount(activity, verify);
  const rate = totalSpeed(activity);
  const progress = active.length ? active.reduce((n, a) => n + a.progress, 0) / active.length : 0;

  return (
    <>
      <aside className="fixed inset-y-0 left-0 z-40 hidden w-24 flex-col overflow-y-auto border-r border-border bg-background px-2 py-4 md:flex">
        <Link to="/" className="grid size-9 shrink-0 place-items-center self-center rounded-sm outline-none focus-visible:ring-2 focus-visible:ring-ring" aria-label="roarr home">
          <Mark className="size-7" />
        </Link>
        <Button
          variant="ghost"
          size="icon-sm"
          onClick={openSearch}
          aria-label="Find a show or movie"
          title="Search (⌘K / Ctrl+K)"
          className="my-3 size-9 self-center text-muted-foreground hover:text-foreground"
        >
          <Search className="size-5" />
        </Button>

        <nav className="flex flex-col gap-1" aria-label="Sections">
          <Item to="/" active={path === "/"} section="Library" />
          <Item to="/shows" active={isShowsPath(path)} section="Shows" />
          <Item to="/movies" active={isMoviesPath(path)} section="Movies" />
          <Item to="/downloads" active={isDownloadsPath(path)} section="Downloads" count={problems} />
          {pendingRequests !== null && <Item to="/requests" active={path === "/requests"} section="Requests" count={pendingRequests} />}
          <Item to="/admin" active={isAdminPath(path)} section="Admin" />
        </nav>

        <div className="mt-auto flex flex-col gap-2 pt-5">
          <button
            onClick={toggleDownloads}
            title="Downloads (D)"
            aria-label="Toggle downloads"
            className="flex cursor-pointer flex-col gap-1 rounded-sm py-2 font-mono text-[10px] text-muted-foreground tabular outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring"
          >
            <Bar label="Downloads" value={progress} stretch segments={8} className="mx-2 h-1" tone={problems ? "bad" : "live"} />
            <span>{rate ? speed(rate) : active.length ? "queued" : "idle"}</span>
          </button>
          <AccountMenu authMode={authMode} />
        </div>
      </aside>

      <header className="sticky top-0 z-40 flex h-12 items-center gap-3 bg-sidebar px-4 md:hidden">
        <Link to="/" aria-label="roarr home">
          <Wordmark className="text-[20px]" markClassName="size-6" />
        </Link>
        <button onClick={openSearch} className="ml-auto grid size-8 cursor-pointer place-items-center text-muted-foreground" aria-label="Find a show or movie">
          <Search className="size-4" />
        </button>
        {authMode !== "none" && <AccountMenu authMode={authMode} mobile />}
      </header>
      <MobileTabs path={path} problems={problems} pendingRequests={pendingRequests} />
    </>
  );
}

function AccountMenu({ authMode, mobile }: { authMode: string; mobile?: boolean }) {
  const { user } = useStore();
  const { openShortcuts } = useShell();
  const signedIn = authMode !== "none";
  const name = signedIn ? (user ?? "you") : "roarr";

  const signOut = async () => {
    try {
      await api.logout();
      forgetLocalCopy();
      location.reload();
    } catch {
      toast.error("Couldn’t confirm sign-out. Try again.");
    }
  };

  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <button
          title={name}
          aria-label={`Account menu for ${name}`}
          className={cn(
            "flex cursor-pointer items-center justify-center gap-1 rounded-sm outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring data-[state=open]:bg-accent",
            mobile ? "size-8" : "h-10",
          )}
        >
          <span aria-hidden className="grid size-7 place-items-center rounded-full bg-accent text-xs font-semibold uppercase">{name.slice(0, 1)}</span>
          {!mobile && <ChevronDown className="size-3 text-muted-foreground" />}
        </button>
      </DropdownMenuTrigger>
      <DropdownMenuContent side={mobile ? "bottom" : "top"} align={mobile ? "end" : "start"} className="w-52">
        {signedIn && (
          <>
            <DropdownMenuLabel className="font-normal">
              <div className="meta">Signed in as</div>
              <div className="mt-1 truncate font-medium">{name}</div>
            </DropdownMenuLabel>
            <DropdownMenuSeparator />
          </>
        )}
        <DropdownMenuItem onSelect={openShortcuts}>
          <Keyboard /> Shortcuts <DropdownMenuShortcut>?</DropdownMenuShortcut>
        </DropdownMenuItem>
        {signedIn && (
          <DropdownMenuItem onSelect={signOut}>
            <LogOut /> Sign out
          </DropdownMenuItem>
        )}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

function MobileTabs({ path, problems, pendingRequests }: { path: string; problems: number; pendingRequests: number | null }) {
  return (
    <nav className="fixed inset-x-0 bottom-0 z-40 flex bg-sidebar pb-[env(safe-area-inset-bottom)] md:hidden">
      <Item mobile to="/" active={path === "/" || isShowsPath(path) || isMoviesPath(path)} section="Library" />
      <Item mobile to="/downloads" active={isDownloadsPath(path)} section="Downloads" count={problems} />
      {pendingRequests !== null && <Item mobile to="/requests" active={path === "/requests"} section="Requests" count={pendingRequests} />}
      <Item mobile to="/admin" active={isAdminPath(path)} section="Admin" />
    </nav>
  );
}
