const positions = {
  Library: "0% 0%",
  Shows: "50% 0%",
  Movies: "100% 0%",
  Downloads: "0% 100%",
  Requests: "50% 100%",
  Admin: "100% 100%",
};

export function NavCub({ section }: { section: keyof typeof positions }) {
  return <span aria-hidden className="nav-lion block size-9 md:size-14" style={{ backgroundPosition: positions[section] }} />;
}
