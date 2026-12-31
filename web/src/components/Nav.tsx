import { ChevronDown, Keyboard, LogOut } from "lucide-react";
import { toast } from "sonner";
import { api } from "@/lib/api";
import { speed } from "@/lib/format";
import { Link, useRouter } from "@/lib/router";
import { useShell } from "@/lib/shell";
import { forgetLocalCopy, isActive, problemCount, useActivity, useStore } from "@/lib/store";
import { cn } from "@/lib/utils";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuSeparator, DropdownMenuShortcut, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { totalSpeed } from "./Downloads";
import { Bar } from "./kit";
import { NavCub, type Section } from "./NavCub";
import mark from "./roarr-mark.svg";
import signature from "./roarr-signature.svg";

export const isDownloadsPath = (p: string) => p === "/downloads" || p === "/activity";
export const isAdminPath = (p: string) => p === "/admin" || p === "/settings";
const isLibraryPath = (p: string) => p === "/" || p === "/shows" || p === "/movies" || p.startsWith("/tv/") || p.startsWith("/movie/");

function trackDip(icon: HTMLSpanElement | null) {
  if (!icon) return;
  const start = () => icon.setAttribute("data-bouncing", "");
  const stop = () => icon.removeAttribute("data-bouncing");
  icon.addEventListener("animationstart", start);
  icon.addEventListener("animationend", stop);
  icon.addEventListener("animationcancel", stop);
  return () => {
    icon.removeEventListener("animationstart", start);
    icon.removeEventListener("animationend", stop);
    icon.removeEventListener("animationcancel", stop);
  };
}

function Item({ to, active, section, count = 0, mobile = false }: { mobile?: boolean; to: string; active: boolean; section: Section; count?: number }) {
  const { openSearch } = useShell();
  return (
    <Link
      to={to}
      title={section === "Search" ? "Search (⌘K / Ctrl+K)" : undefined}
      onClick={section === "Search" && active ? (e) => {
        if (e.metaKey || e.ctrlKey || e.shiftKey) return;
        e.preventDefault();
        openSearch();
      } : undefined}
      aria-current={active ? "page" : undefined}
      className={cn(
        "group relative flex flex-col items-center gap-1 rounded-sm text-muted-foreground transition-colors duration-75 outline-none hover:text-foreground focus-visible:text-foreground focus-visible:ring-2 focus-visible:ring-ring aria-[current=page]:font-medium aria-[current=page]:text-paper",
        mobile ? "flex-1 py-2 text-[11px]" : "shrink-0 py-1 text-xs",
      )}
    >
      {mobile && active && <i aria-hidden className="absolute inset-x-6 top-0 h-1 bg-paper" />}
      <span className={cn("grid place-items-center", mobile ? "h-9" : "h-14 w-16 rounded-xl group-aria-[current=page]:bg-accent")}>
        <span className="nav-cub" ref={trackDip}>
          <NavCub section={section} />
        </span>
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
  const { verify } = useStore();
  const { activity } = useActivity();
  const { toggleDownloads } = useShell();
  const active = activity.filter(isActive);
  const problems = problemCount(activity, verify);
  const rate = totalSpeed(activity);
  const progress = active.length ? active.reduce((n, a) => n + a.progress, 0) / active.length : 0;

  return (
    <>
      <aside className="fixed inset-y-0 left-0 z-40 hidden w-24 flex-col overflow-y-auto border-r border-border bg-background px-2 py-4 md:flex">
        <Link to="/" className="grid size-9 shrink-0 place-items-center self-center rounded-sm outline-none focus-visible:ring-2 focus-visible:ring-ring" aria-label="roarr home">
          <img src={mark} className="w-9" alt="" />
        </Link>
        <Sections problems={problems} />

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

      <header className="sticky top-0 z-40 flex h-12 items-center justify-between gap-3 bg-sidebar px-4 md:hidden">
        <Link to="/" aria-label="roarr home">
          <img src={signature} className="h-6 w-auto" alt="" />
        </Link>
        {authMode !== "none" && <AccountMenu authMode={authMode} mobile />}
      </header>
      <Sections mobile problems={problems} />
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
          <NavCub section="Account" />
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

function Sections({ mobile = false, problems }: { mobile?: boolean; problems: number }) {
  const { path } = useRouter();
  const { pendingRequests } = useStore();
  return (
    <nav
      aria-label="Sections"
      className={mobile ? "fixed inset-x-0 bottom-0 z-40 flex bg-sidebar pb-[env(safe-area-inset-bottom)] md:hidden" : "mt-4 flex flex-col gap-1"}
    >
      <Item mobile={mobile} to="/search" active={path === "/search"} section="Search" />
      <Item mobile={mobile} to="/" active={isLibraryPath(path)} section="Library" />
      <Item mobile={mobile} to="/downloads" active={isDownloadsPath(path)} section="Downloads" count={problems} />
      {pendingRequests !== null && <Item mobile={mobile} to="/requests" active={path === "/requests"} section="Requests" count={pendingRequests} />}
      <Item mobile={mobile} to="/admin" active={isAdminPath(path)} section="Admin" />
    </nav>
  );
}
