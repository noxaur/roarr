const positions = {
  Search: "0% 0%",
  Library: "50% 0%",
  Downloads: "100% 0%",
  Requests: "0% 100%",
  Admin: "50% 100%",
  Account: "100% 100%",
};

export type Section = Exclude<keyof typeof positions, "Account">;

export function NavCub({ section }: { section: keyof typeof positions }) {
  const size = section === "Account" ? "size-8" : "size-9 md:size-14";
  return <span aria-hidden className={`nav-lion block ${size}`} style={{ backgroundPosition: positions[section] }} />;
}
