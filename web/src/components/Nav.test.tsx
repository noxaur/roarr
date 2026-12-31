import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, expect, it, vi } from "vitest";
import { Router } from "@/lib/router";
import { ShellCtx } from "@/lib/shell";
import { Nav } from "./Nav";

const shelf = {
  activity: [],
  verify: [],
  pendingRequests: null as number | null,
};
vi.mock("@/lib/store", async (load) => ({ ...await load<typeof import("@/lib/store")>(), useStore: () => shelf, useActivity: () => shelf }));

afterEach(() => vi.unstubAllGlobals());

function renderNav(path: string, requests: number | null, authMode = "none") {
  shelf.pendingRequests = requests;
  vi.stubGlobal("location", new URL(path, "http://localhost"));
  return renderToStaticMarkup(
    <Router>
      <ShellCtx.Provider value={{ openSearch: vi.fn(), toggleDownloads: vi.fn(), openShortcuts: vi.fn() }}>
        <Nav authMode={authMode} />
      </ShellCtx.Provider>
    </Router>,
  );
}

function render(path: string, requests: number | null) {
  return renderNav(path, requests).split("</aside>")[0];
}

it.each([["/search", "Search"], ["/tv/1", "Library"], ["/movie/12", "Library"], ["/shows", "Library"], ["/movies", "Library"], ["/activity", "Downloads"], ["/settings", "Admin"]])(
  "marks the current sidebar section for %s",
  (path, label) => {
    const links = render(path, null).match(/<a\b.*?<\/a>/gs) ?? [];
    const current = links.filter((link) => link.includes('aria-current="page"'));
    expect(current).toHaveLength(1);
    expect(current[0].replace(/<[^>]+>/g, "")).toBe(label);
  },
);

it("only shows Requests when configured and badges pending requests", () => {
  expect(render("/", null)).not.toContain('href="/requests"');
  expect(render("/", 0)).toContain('href="/requests"');
  expect(render("/", 3).replace(/<[^>]+>/g, "")).toContain("Requests3");
});

it("keeps one Library destination for both kinds of titles", () => {
  for (const section of renderNav("/", null).split("<nav ").slice(1)) {
    const links = section.split("</nav>")[0].match(/href="[^"]*"/g);
    expect(links).toEqual(['href="/search"', 'href="/"', 'href="/downloads"', 'href="/admin"']);
  }
});

it("keeps the desktop navigation compact with no sidebar toggle", () => {
  const sidebar = render("/shows", 3);
  expect(sidebar).not.toMatch(/aria-label="(Expand|Collapse) sidebar"/);
  expect(sidebar).toContain('href="/search"');
  expect(sidebar).not.toContain("Edit icon bounce");
  expect(sidebar).toContain('aria-label="Toggle downloads"');
  expect(sidebar).toContain('aria-label="Account menu for roarr"');
  expect(sidebar).toContain('class="nav-lion block size-8"');
});

it("uses the same artwork for each shared desktop and mobile destination", () => {
  const [desktop, mobile] = renderNav("/shows", 2).split("</aside>");
  const icons = (html: string) => html.split("<nav ")[1].split("</nav>")[0].match(/<span [^>]*class="nav-lion [^>]*>/g) ?? [];
  expect(new Set(icons(desktop)).size).toBe(5);
  expect(icons(mobile)).toEqual(icons(desktop));
});

it("keeps the account menu on phones when signed in", () => {
  const header = renderNav("/", null, "basic").split("</aside>")[1];
  expect(header).toContain('aria-label="Account menu for you"');
});
