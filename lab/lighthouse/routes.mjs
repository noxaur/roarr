export const routes = {
  home: "/", tv: "/tv/1", movie: "/movie/11", shows: "/shows", movies: "/movies",
  downloads: "/downloads", requests: "/requests", admin: "/admin",
  picking: "/admin#picking", behaviour: "/admin#behaviour", import: "/admin#import",
  checks: "/admin#checks", av1: "/admin#av1", connections: "/admin#connections", signin: "/admin#signin",
};

const mobileRoutes = ["home", "tv", "movie", "downloads", "requests", "connections"];
export const scenarios = [
  ...Object.keys(routes).map(name => ({ name })),
  ...mobileRoutes.map(name => ({ name, mobile: true })),
  { name: "home", large: true },
  { name: "home", mobile: true, large: true },
].map(({ name, mobile = false, large = false }) => ({
  name, mobile, large, id: `${mobile ? "mobile" : "desktop"}-${name}${large ? "-large" : ""}`,
}));

export function selectScenarios(ids) {
  if (ids === undefined) return scenarios;
  const requested = new Set(ids.split(","));
  for (const id of requested) {
    if (!scenarios.some(s => s.id === id)) {
      throw new Error(`Unknown scenario "${id}". Choose from ${scenarios.map(s => s.id).join(", ")}`);
    }
  }
  return scenarios.filter(s => requested.has(s.id));
}

// Runs in the measured page. A 200 can also be the SPA fallback or a loading skeleton.
export function checkPage(name, large) {
  const main = document.querySelector("main");
  const visible = (selector) => {
    const el = main?.querySelector(selector);
    if (!el?.checkVisibility({ opacityProperty: true, visibilityProperty: true })) {
      throw new Error(`${name}: no visible ${selector}`);
    }
    return el.innerText.trim();
  };
  const title = visible("h1");
  const heading = {
    home: "Library", tv: "Severance", movie: "Dune: Part Two", shows: "Shows",
    movies: "Movies", downloads: "Downloads", requests: "Requests",
  }[name] ?? "Admin";
  if (title !== heading) throw new Error(`${name}: expected ${heading}, found ${title}`);

  if (["home", "shows", "movies"].includes(name)) {
    const shows = main.querySelectorAll('a[data-sel^="tv:"]').length;
    const movies = main.querySelectorAll('a[data-sel^="movie:"]').length;
    const evidence = `${title}, ${shows} shows and ${movies} movies`;
    if (shows !== (name === "movies" ? 0 : large ? 1000 : 5) ||
        movies !== (name === "shows" ? 0 : large ? 1000 : 4) ||
        (shows && !visible('a[href="/tv/1"]').includes("Severance")) ||
        (movies && !visible('a[href="/movie/11"]').includes("Dune: Part Two"))) {
      throw new Error(`Unexpected shelf: ${evidence}`);
    }
    return evidence;
  }

  if (name === "tv") {
    const seasons = [...main.querySelectorAll("section button[aria-expanded]")].filter(button => button.innerText.startsWith("Season "));
    const complete = seasons.length === 2 && seasons.every((button, i) =>
      button.checkVisibility() && button.innerText.includes(`Season ${i + 1}`) &&
      button.closest("section").querySelectorAll("button.cell").length === 10);
    if (!complete) throw new Error("Expected two seasons of ten episodes each");
    return `${title}, 2 seasons and 20 episodes`;
  }

  const [selector, value] = {
    movie: ["section dl", "Bluray-2160p"],
    downloads: ['section a[href="/tv/1"]', "Severance"],
  }[name] ?? [];
  if (selector) {
    if (!visible(selector).includes(value)) throw new Error(`${name}: missing ${value}`);
    return `${title}, ${value}`;
  }

  const [tab, content] = {
    requests: ["Waiting", "Approve and get"],
    picking: ["Release rules", "Resolutions"],
    behaviour: ["Behaviour", "Watch first"],
    import: ["Import", "roarr can use library.json"],
    checks: ["Checks", "/usr/bin/ffprobe"],
    av1: ["Conversion", "libsvtav1"],
    connections: ["Connections", "Prowlarr"],
    signin: ["Sign-in", "Who can sign in"],
  }[name === "admin" ? "picking" : name];
  const active = visible('[role="tab"][aria-selected="true"]');
  if (tab !== active || !visible('[role="tabpanel"]:not([hidden])').includes(content)) {
    throw new Error(`${name}: expected ${tab} with ${content}, active tab is ${active}`);
  }
  return `${title}, ${active}, ${content}`;
}
