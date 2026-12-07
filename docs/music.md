# Music

roarr gets music with `MUSIC_ROOT` set (roarr chooses one, see
[Library folders](#library-folders)) or Lidarr connected: search an
artist, pick albums, **Get**. Without Lidarr, roarr keeps the music library
itself, whatever `IMPORT_MODE` says, since nothing else could keep it. The
download, the import, the blocklist and replacements are then the native
import's (see [native-import.md](native-import.md)). With Lidarr, see
[Lidarr](#lidarr). This doc records what is different for music and why.

## Model

| Video | Music | Why |
|---|---|---|
| Show / movie | Artist | The page you open, the folder on disk, the library entry. |
| Episode | Album (a MusicBrainz release group) | What a release covers and the planner fills. |
| Season pack, complete series | Discography | The cheap way to cover many items; the planner weighs it the same way. |

An album's id is a 31-bit hash of its MusicBrainz id
(`musicbrainz.AlbumID`). The planner, the store's episode lookups and the
UI count items by int, and a hash needs no stored mapping. Its files are
recorded with `Episodes = [albumID]`, so `Store.ForEpisode` and the
importer's replace logic work unchanged. An artist's library id is
`2^32 +` the hash of its MusicBrainz id, past every TMDB and TVDB id.

An album is in an artist's "Missing" count only when someone asked for it
(`Title.Monitor`) and it is not on disk. Counting every studio album
was rejected: getting one album would mark the rest of the discography
missing.

## Metadata

MusicBrainz, and covers from the Cover Art Archive. Neither needs an account
or a key, and both are the source Lidarr and Jellyfin's own music plugins
use, so names match.

- One request loads an artist page: the release-group browse with
  `inc=artist-credits` returns the albums and the artist's name. Looking
  up the artist first would add a second request, and MusicBrainz serves
  one request per second per client. The cost: the release groups carry
  no aliases, so an artist with albums is matched by its name alone.
- The client (`internal/musicbrainz`) takes turns, a second apart, and
  lives on `App`, not in the rebuilt `Clients`, so the limit holds across
  settings changes. A 503 ("busy") is tried twice more, 2 and 4 seconds
  later: MusicBrainz sends it to everyone at peak hours, not only to
  clients over the limit, and a page that fails on it looks broken.
- The page lists studio albums and EPs, and the rest (live, compilations,
  remixes) behind one "Show N more" line, unless one is on disk or asked
  for: Radiohead has 27 of 418, 319 of them live bootlegs.
- Artist search is its own endpoint (`GET /api/discover/music`), and the
  palette shows it as its own group. One endpoint for everything would make
  every show and movie search wait for MusicBrainz.
- A stored artist's albums are loaded again after 24 hours, when its page
  opens. A failed load keeps the stored list, and an album that leaves the
  metadata keeps its place while it has files or was asked for, so its
  files stay on the page.
- MusicBrainz has no artist pictures. The artist's poster is the cover of
  its first studio album.

## Search

Prowlarr category 3000 (Audio). Per indexer: one query for the artist,
which brings every album and discography, and one per selected album
when at most three are selected. An indexer with `artist` (and `album`)
music-search parameters gets `{Artist:...}{Album:...}`; others get free
text. All queries are focus priority: an artist page has no prefetch, as
the artist query already covers the page.

`release.ParseMusic` reads both naming styles: `Artist - Album (Year)
[FLAC 24-96]`, and scene names (`Artist-Album-WEB-2014-GRP`, fields joined
by `-`, words by `_`). It costs about a fifth of the video parser.

| Matching | Rule |
|---|---|
| Artist | The name or an alias, with a leading "The" ignored. |
| Album | The exact name; then the name without the years at its end ("Untrue 2007"); then the longest album name that starts it ("OK Computer Collector's Edition"). An exact name wins over a prefix, so "OK Computer OKNOTOK 1997 2017" is its own album. |
| Discography | Every studio album (no secondary type: not live, compilation, soundtrack, remix, demo), within the years it names. |

Scoring (`release.ScoreMusic`): lossless first, and CD-quality FLAC above
24-bit, which is the same music at three times the size; then lossy by
bitrate (320/V0, 256, V2/192). Seeders, preferred groups and blocked terms
count as for video. Without Lidarr, usenet releases are rejected: roarr
downloads music through qBittorrent. A release under 60 MB per album (lossless) or 15 MB
(lossy) is rejected as a single, a sample or a fake. Music has no
preferences of its own yet: adding format preferences was left until
someone needs other than lossless.

## Import

`MUSIC_ROOT/Artist/Album (Year)/<path below the album folder>`. The artist
folder has no year: an artist's year is when it began, which no player
looks for.

- An album is imported when all of its files have finished: its first
  track replaces the album on disk, so a download that stalls halfway
  would leave half an album.
- A file belongs to the album its nearest folder names (`Radiohead - OK
  Computer (1997)`, `1997 - OK Computer`, `OK Computer`) and keeps its path
  below that folder, so `CD1/` and `CD2/` stay. A discography folder
  names no album: its name would match a self-titled album. When no
  folder names an album and the release is one album, every file is that
  album's.
- Track names are kept. Players read the tags; renaming would need tag
  reading in roarr, and a cue sheet names the tracks as they are.
- Audio, cover art (`.jpg`, `.png`), lyrics (`.lrc`) and cue sheets are
  imported, art only for an album that has tracks. Logs, playlists and the
  rest are not.
- Quality is the release's (`release.MusicRank`). A better release of an
  album replaces all of the album's files on its first track: the old
  release's tracks have other names, so a file-by-file replace would leave
  both. Its own tracks never replace each other (same info-hash).
- Verification and AV1 conversion read video, so music skips both, and
  watch-first does not apply.

## Library folders

Music and audiobooks need a folder of their own, and a user who never set
one would not know the features exist. So `app.autoRoots` chooses each
missing one, once per kind: `Import.RootsChosen` lists the kinds whose
folder was ever set, by the user or by roarr, so one the user clears
stays cleared:

1. Jellyfin's music or books library, when roarr can write its folder:
   that is where the user already keeps them.
2. Otherwise a folder next to the TV or movie library, an existing
   `music`, `audiobooks` or `books` in any case, else a new one. Next to
   the others means the same disk and Docker mount, so imports hardlink.
   Jellyfin gets a library for it, but only when it sees the folder at the
   same path (one of its libraries is next to it) and has none of that
   kind: a library at a path Jellyfin lacks would stay empty. When
   Jellyfin refuses the folder anyway (it mounts only the TV and movie
   folders), the folder stays roarr's, without a library.

It waits for Jellyfin to answer before choosing (up to a minute and a
half after a start; otherwise at the next settings change), since without
its list roarr could add a second music library, and a folder whose
Jellyfin library could not be added waits for the next try. Saving the
folders keeps the search engine (`rebuild` replaces it only when Prowlarr
or search settings change), so it never cuts off a running search. Asking the user instead
was rejected: one more question at setup for a folder almost every
homelab has the same answer to.

## Lidarr

With Lidarr connected, music is Lidarr's in either `IMPORT_MODE`, as shows
are Sonarr's in arr mode. Running standalone (see
[native-import.md](native-import.md)) drops Lidarr with Sonarr and Radarr,
and music is roarr's again.

- The library and artist pages come from Lidarr: one artist list and one
  list of every album per refresh, not one request per artist. An artist's
  id is Lidarr's; its albums keep roarr's ids, the hash of the release
  group, which is Lidarr's `foreignAlbumId`. Search, matching, the planner
  and the page are unchanged, and only a grab maps the ids to Lidarr's.
- The page lists albums and EPs, as roarr's own library does, plus any
  other release with files. A metadata profile that adds singles would
  otherwise bury the albums.
- **Get** adds a missing artist with monitoring set to none and no search
  of its own (the first metadata profile, the quality profile named
  Lossless if there is one), waits for Lidarr to list its albums, monitors
  the albums asked for and pushes the release. A declined release goes
  through the same bypass as Sonarr's and Radarr's: any-quality profile,
  then Lidarr's own "grab anyway". "Missing" is monitored and not on disk,
  as in Lidarr.
- Lidarr imports, also in native mode. It files tracks by their tags,
  matched against its track lists, and roarr's importer reads no tags.
  roarr importing into Lidarr's folders would leave files Lidarr cannot
  match.
- Taking over Lidarr's library in native mode was left out: roarr's own
  music library has no monitoring yet, so taking over would lose what
  Lidarr watches.

## Soulseek

Public trackers hold popular music; small, foreign and older artists are
on Soulseek. roarr asks slskd, the Soulseek client with an HTTP API,
beside Prowlarr, for the kinds it keeps itself (not music Lidarr keeps:
Lidarr could not take the release).

- **slskd, not the protocol in roarr.** Soulseek needs a logged-in account,
  a listening port, peer connections and queues. slskd does all of it and
  runs as one more container, as qBittorrent does for torrents.
- **A peer's folder is a release.** Peers share folders, not releases, so
  each folder with audio (and its `CD1`/`Disc 2` folders) becomes one, named
  "Artist - Album [FORMAT]" from the folder path with the artist and dates
  taken off the folder's name ("2021 - ingredients", "[2022.03.30]
  chilldspot - around dusk"). The format comes from the files. Matching and
  scoring are then the torrents': a folder that names no album of the
  artist is rejected. Seeders stand for the peer's free slot and speed.
- **Searches stop when answers do.** slskd lists a search's answers only
  once it ends, and almost all arrive in the first two seconds of a search
  that runs eight. roarr stops a search when no new peer answered for 1.5
  seconds (about five seconds in all) and sends its releases in one batch.
  slskd starts one search at a time, so roarr starts them in turn. Answers
  are cached as long as indexer results.
- **A download is a torrent to the importer.** A job reads slskd's
  transfers as a torrent and its files, so planning, the album-at-once
  import and replacement are shared. A file's path in the release
  ("Album/CD1/01.flac") is kept for planning; where slskd saved it is
  resolved apart. A track the peer refuses or a peer that sends nothing for
  an hour fails the release, and roarr gets another, from another peer: the
  blocklist names the peer's folder, not the made-up name other peers'
  folders share. A cover that fails is left out.
- **The download folder** comes from slskd (`/api/v0/options`, which needs
  an `administrator` API key), mapped by `QBIT_PATH_MAP` when roarr mounts
  it elsewhere. slskd saves a file in a folder named after the peer's folder
  and renames one whose name is taken, so roarr deletes a download once it
  is imported, only the files it saw to be its own at their names, and
  refuses a second download that would share a folder while the first
  runs. A peer's file or folder name that is not a plain name is left out,
  so nothing roarr touches is outside slskd's folder.

## Not yet

- **Monitoring.** Nothing searches for an artist's new albums, and the
  missing, air-date, RSS and upgrade searches skip music. Music titles are
  stored unmonitored so every one of those loops leaves them alone, and the
  library shows them as wanted.
- **Tag-based matching.** A release whose folders name no album and that
  holds several albums is imported only for the albums its folders name.
