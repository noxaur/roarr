const positions = {
  Library: "0% 0%",
  Shows: "33.333333% 0%",
  Movies: "66.666667% 0%",
  Search: "100% 0%",
  Downloads: "0% 100%",
  Requests: "33.333333% 100%",
  Admin: "66.666667% 100%",
};

export function NavCub({ section }: { section: keyof typeof positions }) {
  return <span aria-hidden className="nav-lion block size-9 md:size-14" style={{ backgroundPosition: positions[section] }} />;
}
