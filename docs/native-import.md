# Native import

`IMPORT_MODE=native` makes roarr the download client and the importer.
Sonarr and Radarr are not necessary. The default is `IMPORT_MODE=arr`:
grabs go to Sonarr/Radarr, as before.

The fresh Compose project selects standalone native import explicitly.
Changing the binary default or reusing the Arr project's configuration
volume would change who manages an existing library on update. A single
parent mount lets roarr hardlink across the two trees while qBittorrent
sees only downloads and Jellyfin has read-only access to the library.

## Flow

```
Get ─► Prowlarr link ─► qBittorrent (category QBIT_CATEGORY)
                               │
          roarr native loop ◄──┘ every 2 s
          1. plan: map torrent files to episodes / main movie file
             skip samples, extras and files outside the assignment
          2. watch-first packs: sequential, rolling file priority
          3. per finished file: before-import hooks
             ─► hardlink | copy | move into TV_ROOT / MOVIES_ROOT
             ─► subtitles next to the video
             ─► library.json ─► after-import hooks
          4. Jellyfin refresh (and Sonarr/Radarr rescan, if they know the title)
```

The code is in three places:

- `internal/importer`: naming, file classes, matching, transfer, path
  mapping, the `library.json` store, the hooks and the guarded delete
  (`delete.go`). It makes no network calls.
- `internal/extract`: unpacks release archives. It makes no network calls.
- `internal/app/native.go`: the backend. It adds torrents, runs the loop,
  connects the activity feed and refreshes Jellyfin. The metadata code is
  in `internal/app/native_meta.go`. The library list, the title pages,
  delete, monitoring and the missing search are in
  `internal/app/native_library.go`.

`app.Backend` is the switch. It has two implementations: `arrBackend`
(the old path, not changed) and `*Native`.

## Library layout

| Content | Path |
|---|---|
| Episode | `TV_ROOT/Show (Year)/Season 01/Show - S01E02.ext` |
| Multi-episode file | `.../Season 01/Show - S01E02-E03.ext` |
| Nonconsecutive episodes | `TV_ROOT/Show (Year)/Season 01/Show - S01E02E04.ext` |
| Special | `.../Season 00/Show - S00E01.ext` |
| Movie | `MOVIES_ROOT/Movie (Year)/Movie (Year).ext` |
| Subtitle | `<video name>.<lang>[.forced][.sdh].<ext>` |

roarr removes characters that are not permitted in names (`<>:"/\|?*`).
It changes `Title: Sub` to `Title - Sub`. The first import of a title
sets the folder name and year. roarr keeps that name, also when the
metadata changes later. A folder taken over from Sonarr or Radarr, or
found on disk, keeps its own name (`Title.Folder`), and a new episode
goes into the season folder that is already there (`Season 1`,
`Specials`). Renaming them was rejected: Jellyfin would see every file as
new, and the files Sonarr and Radarr placed are still seeding.

## Metadata

| Source | When roarr uses it |
|---|---|
| Sonarr / Radarr | When configured and the title is in them. Release names follow their TVDB episode numbering, so this source matches best. |
| TMDB through Seerr (`/api/v1/tv/{id}`, `/tv/{id}/season/{n}`, `/movie/{id}`) | All other cases. This adds no new dependency: roarr already uses Seerr for discovery. |
| Jellyfin | Not a metadata source. It only knows titles that are already in the library. |

When Sonarr is not configured, show pages come from TMDB through Seerr.
When Radarr is not configured, movie pages come from TMDB through Seerr.
Episodes that roarr imported show as on disk. Episodes that roarr is
downloading show as queued.

## Native library (no Sonarr/Radarr)

When `IMPORT_MODE=native` and Sonarr is not configured, roarr keeps the
show library itself. When Radarr is not configured, it keeps the movie
library itself. The source is `library.json`. The API shapes do not change,
so the UI works as in arr mode. With Sonarr or Radarr configured, that
kind stays in Sonarr or Radarr. Title pages and Auto also check active
roarr jobs because direct downloads can be absent from the upstream queue.

| Item | Native library |
|---|---|
| Library id | The TMDB id at first import, or 1073741824 + the TVDB id if TMDB is unknown. A later TMDB match supplies metadata while the original id and key keep links, jobs and file records together. |
| Episode id | `season × 10000 + episode` (S01E02 is 10002). |
| Library list | Every title that roarr tracks: titles you got, with their files. |
| On disk | Videos that roarr imported, and other videos in the title folder (`Season NN/` for shows). |
| Downloading | Episodes of roarr jobs that are not finished. |
| Metadata | TMDB through Seerr. The episode lists of monitored shows load again every 6 hours, and on **Refresh**. If Seerr is not available, roarr uses the stored list, and grabs for tracked titles still work. |

The automatic pass updates each show in memory as soon as its episode
list arrives. It skips a reply if the show was removed, unmonitored or
given newer metadata during the lookup. Each save rewrites the whole
library, so the pass saves every 32 lookups and on exit, including
cancellation. Counting failed lookups too keeps a Seerr outage from
delaying the save until the end of a long pass. With writable storage,
a crash can repeat up to one unsaved batch of lookups.

Manual refreshes, edits and imports still save immediately. Every save
writes the current library, including pending episode lists and upgrade
checks, so a later flush cannot replay old titles over edits or deletions.
A failed write leaves these updates pending for the next save. Graceful
shutdown retries any unsaved automatic refreshes in case storage
recovered after the last checkpoint.

Release matching needs episode numbers and file presence. With a complete,
fresh episode list, a search can check disk and the queue without waiting
for Seerr or parsing file quality. A cached show page can serve a search.
The reverse would leave the page without its overview and file details,
so the first page opened after a cold search still loads them.

### Monitoring

A title is monitored until you turn it off or delete its movie file. These episodes of a monitored
show are monitored:

- Episodes that qBittorrent accepted, until you delete them. A refused grab leaves monitoring alone.
- The episodes that you monitor yourself (episode, season).
- Episodes that air after roarr started to track the show. Specials
  (season 0) only when you monitor them.

"Missing" is a monitored episode that aired, is not on disk and is not
downloading. Episodes without an air date are not aired. A movie is
missing when it is monitored and not on disk.

### Delete

| Action | Endpoint | Result |
|---|---|---|
| Episodes, season | `POST /api/tv/{id}/episodes` `{"action":"delete","episodeIds":[...],"removeTorrent":false,"keepMonitored":false}` | Deletes the videos of these episodes and the subtitles that roarr placed with them. |
| Movie file | `DELETE /api/movie/{id}/file[?removeTorrent=1][&keepMonitored=1]` | Deletes the movie video and its subtitles. |
| Title | `DELETE /api/{kind}/{id}[?deleteFiles=1][&removeTorrent=1]` | Stops tracking the title. Removes its unfinished torrents from qBittorrent, with their data. `deleteFiles=1` deletes all its files. `removeTorrent=1` also removes its finished torrents. |

Safety rules:

- A title stays visible with monitoring paused until all requested video deletions succeed. Otherwise a refused path would lose its retry action while Jellyfin could still play the file.
- roarr deletes a file only when `library.json` has a record of it.
  Videos placed by hand, by Sonarr or by Radarr stay. The result tells you
  how many stayed.
- roarr saves the removal of the file records before deleting the videos.
  A failed save leaves the files in place. Otherwise an old record could
  authorize deleting a different file at the same path after a restart.
  If a video cannot be removed, roarr restores its record.
- The path must be inside `TV_ROOT` (shows) or `MOVIES_ROOT` (movies).
  roarr resolves symbolic links in the folders first. A path with `..`, a
  path outside the folder, a path through a link to another folder, and a
  folder are refused.
- Sidecar files that roarr did not place (for example, subtitles you
  added) stay.
- Folders that are empty after the delete are removed, up to the library
  folder. The library folder itself stays. A successful video unlink also
  retires its conversion before another import can reuse the path. An
  already absent video can be forgotten by the library, but gives the
  converter no proof that the storage is online.
- `removeTorrent` keeps a torrent if any other library file still uses it.
  Cleanup checks only matching paths and treats only a definite absence
  as missing. Active jobs protect both possible IDs of a hybrid torrent.
  A failed pack is still in use while a finished video awaits import or
  a stall awaits a progress check.
  If qBittorrent refuses cleanup after library deletion, a failed job
  retains the hash for an explicit retry.
- A file that holds more than one episode (`S01E01-E02`) is deleted when
  you delete one of its episodes.
- There is no recycle bin. A deleted file is gone.

A delete also stops monitoring what it deleted: the episodes, or the
movie. Deleting means you are done with it, and the missing search would
otherwise download it again. Asking each time, as arr mode does, was
rejected: keeping a deleted file monitored is the rare case, and **Get**
monitors it again. **Replace** deletes with `keepMonitored`, so a search
that finds nothing leaves the item to the missing search. The change is
saved before qBittorrent removes the torrent, so no search sees the file
gone and still monitored.

After a delete, Jellyfin refreshes the title. When the title folder is
gone, Jellyfin scans the whole library.

### Missing search

- **Get missing** on the library shelf sends `missingOnly` to `POST /api/auto`
  for shows. It uses the monitored gaps counted on the shelf, including
  monitored specials, and skips individual episodes already in the queue.
  An explicit episode pick can still include an unmonitored episode.
- **Manual:** **Search** on a title (`POST /api/{kind}/{id}/command/search`)
  searches for its missing items. A movie is searched also when it is not
  monitored. **Search** for selected episodes
  (`POST /api/tv/{id}/episodes` with `"action":"search"`) searches for
  those episodes.
- **Periodic:** `MISSING_SEARCH_HOURS=N` (settings: `import.missingSearchHours`)
  searches all monitored titles every N hours. The first pass starts 10
  minutes after roarr starts. The default is 24; `0` turns it off.
- **New episodes:** a monitored episode that aired and is missing is
  searched from its air date on: every hour for the first two days, every
  4 hours until day 6, every 12 hours until day 14. Then the periodic
  search covers it. Air dates are days and releases come hours after the
  broadcast, so a fixed delay after the air time is not possible. The
  schedule is kept in memory; after a restart each recent episode is
  searched once more, which costs less than a stored schedule per episode.
- **RSS sync:** every `RSS_SYNC_MINUTES` (settings: `import.rssMinutes`,
  default 15, `0` off) roarr reads each indexer's feed of new releases
  (the Torznab query without a search term). A new item that names a
  monitored title, and an episode or movie it misses, starts a search for
  those items; an item at the quality cutoff does the same for files below
  it. A release is then grabbed minutes after it appears, whatever the air
  date says, and the cost is one query per indexer per poll however large
  the library is. Decisions:
  - The item starts a search; it is not grabbed as it is. The search makes
    the pick **Get** makes (scores, blocklist, packs, the same release on a
    better indexer), and a second way to pick a release would drift from
    the planner. The indexers whose feed brought the item drop their cached
    answers first, so the search sees it.
  - Feed queries are never cached and wait behind every other query in the
    indexer's queue (`search.PFeed`), so a poll never delays a search a
    person waits for.
  - An episode up to a week before its listed air date counts as missing
    when a feed shows a release of it. TMDB lists the original broadcast
    in one country; simulcasts and streaming drops come days earlier, and
    the release itself shows the episode is out. The air-date searches
    still wait for the date: they have no such proof.
  - A feed can announce an episode or a whole season before TMDB lists it.
    If a named episode is unknown or a season pack covers no known episodes,
    RSS rechecks the item while it stays in the feed. It requests an update
    if the last successful refresh is missing or over an hour old. A complete
    series names no new season.
  - An unsuccessful search gets up to three retries. Waiting for metadata
    or for another search on the same title costs no attempt. If the list
    grows to cover more episodes in the release, the search can start again.
    Each indexer's counter expires three days after first sighting, even
    if the item leaves the feed. A restart clears this memory.
  - The air-date searches and the periodic missing search stay. A feed
    shows only what is new: they catch what appeared while roarr was down,
    and indexers whose feeds are empty or filtered.
  - With Sonarr and Radarr (`IMPORT_MODE=arr`, or a kind roarr does not
    keep), their own RSS sync grabs new releases, so roarr does not read
    the feeds for that kind.
- **Upgrades:** the periodic pass also searches a title whose monitored
  files are below the quality cutoff, at most once a week per title
  (`Title.UpgradeAt`). The cutoff is the first preferred resolution (or
  higher) from a WEB-DL or better source (`release.Prefs.AtCutoff`). Only
  releases at the cutoff are taken, so a file is replaced once, by what you
  asked for, and not step by step through every slightly better release.
  Files of unknown quality (renamed, no release recorded) are left alone.
  The pass saves pending check times before each search and on exit,
  including cancellation. A crash between saves can repeat local checks.
  Sonarr's quality profiles were not copied: the release preferences
  already say what you want, and a second set of rules would disagree with
  them.

A search uses the same planner as **Get**: Prowlarr, the release scores,
the pack/episode plan. It grabs the best plan. It runs in the background,
one title at a time, with a 5-second pause between titles. One title has at
most one search at a time. A search roarr starts on its own (periodic, air
date, RSS, upgrade) checks monitoring again just before each grab, and
drops what stopped being monitored: a search takes seconds, and a delete or
an unmonitor in that time must win. A search you ask for does not check. Grabs show in the activity feed. The result is
in the log.

## qBittorrent compatibility

The [4.x WebUI](https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-4.1))
and [5.x WebUI](https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0))
use different replies for login and add. roarr reads the reply directly so
a grab needs no version probe. The first batch of priority changes checks
the Web API version because versions before 2.2 interpret a list of IDs as
file zero. Only a missing `start` endpoint warrants the
4.x `resume` call. Retrying after a server error could hide the failure.

A [hybrid torrent](https://www.bittorrent.org/beps/bep_0052.html) can have
two IDs depending on the libtorrent build. roarr uses the ID returned by
qBittorrent 5.2 or looks for both the v1 hash and the first 20 bytes of the
v2 hash on older servers. An accepted hybrid keeps both IDs across restarts
until the first successful lookup. A magnet without a usable ID is refused before
submission because roarr could lose track of a stopped download.

An indexer's download link can expire while another copy of the same
torrent is still available. A direct grab can try eligible cross-post
links until it resolves the selected hash. Retries stop before submission
because a lost reply can mean qBittorrent already accepted the torrent.

Both import modes retry watch-first setup before starting a stopped pack.
A stopped magnet with an empty file list has to start first to fetch metadata.
Client and storage errors stay on the job while polling continues. A failed
delete stops replacement before library files are removed or another grab
starts.

Native and watch-first jobs select a video if it contains an assigned
episode, including a requested replacement. A multi-episode video is
indivisible. Only grabs without assignments take every missing episode.
Checking the library alone would select a queued single again as a pack
extra. Conversely, a pack title cannot prove that an unassigned episode
will arrive, so it cannot satisfy a failed single. When qBittorrent reuses
an active native torrent, its job keeps the earlier assignments and import
progress while enabling the additional files.

qBittorrent reports a full disk as `error` and does not resume just because
space returns. Its torrent list provides no more specific cause. Once a
minute roarr asks for errored torrents and starts only unfinished ones
tracked by native import, watch-first or an active Sonarr/Radarr queue.
The timer runs independently of browser sessions and media verification.
A successful start can still fail at the next write, so the next poll
decides whether to retry. Paused, stopped and missing-file states stay
untouched by recovery.

## Failed downloads and the blocklist

An add conflict can mean the torrent already exists. roarr reuses it when
qBittorrent lists the hash and tries another release when the list is
empty. Once an add succeeds, an empty list can mean the torrent is still
arriving. Tracking the accepted hash through the normal timeout avoids
starting two downloads. A failed list request never proves absence.

A lost add reply leaves two possibilities. The client may already have
the torrent, or the request may have failed. roarr checks the submitted
IDs without posting again. If the result is still unknown, the native job
reserves the selection across restarts and keeps the title metadata until
the torrent appears. Only then does monitoring change. A torrent already
listed before the add cannot confirm it. If that first lookup failed,
roarr also checks the category before taking over the download. An empty
list after the ten-minute appearance window frees the selection without
blocklisting or replacing a release the client may never have received.

If roarr cannot save a job, Get and Auto warn that a restart could lose
it. They exclude the job from confirmed counts even though it stays in
memory. A blocked job file can leave its directory writable, so roarr
tries to keep a complete recovery snapshot beside it as `.pending`.
The next poll retries the save even without torrent progress. Promoting
the snapshot by rename prevents stale jobs from returning on restart.

Queued replacements belong to the failed job. Removing it and adding the
same hash again leaves the new download alone.

When a download fails because of the release, roarr replaces it. The
release goes on the blocklist (`/config/blocklist.json`), the torrent and
its data leave qBittorrent, and the planner picks again for the episodes
(or the movie) that are still missing. The new download shows in the
activity feed. A partial replacement leaves a failed row with the missing
episodes. Retrying checks the library and other downloads again so it
can search just the remaining episodes. A stalled torrent
and a replacement in progress stay in flight because roarr is still
handling them. Only a failure that needs a decision counts toward the
Downloads badge.

| Failure | When |
|---|---|
| Dead | No peer sends the metadata for 30 minutes, or the torrent never shows in qBittorrent for 10 minutes. Only qBittorrent's answer of an empty file list counts as missing metadata. A failed call is tried again on the next pass, because a dead verdict deletes the download. |
| Stalled | qBittorrent reports `stalledDL` and no data arrived for 1 hour. |
| Fake | Verification fails (see [Hook points](#hook-points)). The download stops at once; the rest of a pack is not downloaded. |
| Nothing usable | Nothing in the torrent or its archives matches the title. |

qBittorrent deletes the whole pack, including the only copy of a video
waiting for library space. Stall replacement therefore waits until each
finished video has been imported or skipped. The worker checks progress
again before deletion because a peer can return while replacement is
queued. The stall timer keeps running for the remaining gaps. A replacement
also checks local file records because Sonarr may still be waiting to
rescan the new imports.

Failures that are not the release's fault (the file cannot be placed, the
torrent was removed by hand) fail the row without a replacement. Timeouts
count from the time roarr runs at the earliest, so a download does not
fail for time roarr was stopped.

- The blocklist matches a search result by info-hash or by its normalized
  name, so the same release from another indexer, or re-hashed by a
  private tracker, is rejected too. Blocklisted results show as rejected
  with the reason. Entries do not expire; remove them under Admin → Import
  (`DELETE /api/blocklist/{id}`).
- It is separate from `verify.json`: verify records are per download and
  are pruned after 30 days, and most failures have no verdict.
- **Remove and blocklist** uses the upstream queue when it has the download.
  Native downloads and watch-first packs without a queue entry go on
  roarr's blocklist after client removal succeeds.
  **Try another release** on a verdict deletes the files the download placed, then
  replaces it the same way.
- Replacements run one at a time on their own loop, so a burst of dead
  torrents does not start a burst of searches. A goroutine per failure was
  rejected for that reason.

## Archives

A release with no video but with archives is unpacked:

1. roarr downloads the archive and every volume of its set. Other files
   (`.nfo`, `.sfv`) are skipped.
2. When the torrent is complete, roarr unpacks each archive into
   `.roarr-unpacked-<hash>/` next to it.
3. roarr matches and imports the unpacked files as usual.
4. When the job ends (done, failed, replaced or removed), roarr removes
   the unpack folder. The library keeps its own hardlink or copy.

The job takes over the unpack folders only after every archive succeeds.
An interrupted pass cleans up and retries after restart. A local read or
write error fails the job without blocklisting the release, since replacing
it would delete a potentially good download. Newly extracted videos and
subtitles get mode `0644` before import so a media server running as another
user can read a hardlink or moved file just as it can a copy.

roarr unpacks ZIP; RAR (new-style `.part01.rar`/`.part02.rar` and old-style
`.rar`/`.r00`, continuing from `.r99` to `.s00`); 7-Zip (including split
`.7z.001`); tar; tar.gz/`.tgz`;
tar.bz2/`.tbz2`; tar.xz/`.txz`; tar.zst; and single-file .gz, .bz2, .xz and
.zst, which becomes one file named without the compression extension.

The unpacker is `internal/extract`, built on `github.com/mholt/archives`. It
is pure Go, so the image stays one binary; it reads RAR through
`nwaples/rardecode` and 7-Zip through `bodgit/sevenzip`. Shelling out to
`unrar` or `7z` was rejected: it adds binaries to the image, and unrar's
licence is not free. Multi-volume RAR is opened by its first volume's name,
so the decoder follows the rest of the set. Split 7-Zip is the one case read
with `sevenzip` directly, because the library takes a single stream.

Limits:

- roarr unpacks only videos and subtitles.
- Entries with absolute names, `..`, drive letters, and links are skipped.
  Every file is written inside the unpack folder.
- The unpacked size can be at most 2 × the archive size + 64 MiB, counting
  every volume. A larger archive (for example, an archive bomb) fails the
  job, and roarr removes what it unpacked. roarr counts the bytes it
  writes; it does not trust the size in the archive.
- At most 5000 entries per archive.
- The unpack runs in the import loop. Other imports wait until it is done.
- Split ZIP (`.zip` with `.z01`) is not supported; use a RAR or 7-Zip
  release instead.

## Matching rules

- **Episode sets.** Search and import share the release parser. In
  `S01E01-E03E05` only the dash fills a range, so E04 stays missing.
  Explicit parts and exceptions narrow pack coverage. A release may span
  seasons, but each video has one season folder. A video naming episodes
  in different seasons is skipped because placing it in either folder
  would lose the other season's numbers.
- **Season from a folder:** if the file name has only `E05`, `Episode 5`
  or `05 - Title`, roarr uses the season from the parent folder
  (`Season 2/`). If no folder gives a season, roarr uses the pack name.
- **Absolute numbers.** A unique number in the metadata identifies its
  episode, including specials. For anime, roarr can also count regular
  episodes from S01E01 when the list is complete and all known numbers
  agree. A gap could shift every later episode. When `S02 - 06` could
  name two different episodes by season and absolute number, roarr
  leaves it unmatched.
- **Episodes not in the metadata:** a file that names such an episode
  (for example, a new episode that TMDB does not list yet) is still
  placed. roarr keeps all episode numbers from the name. The placement
  has the flag `unverified`.
- **Two files for one episode:** roarr prefers a file that can be imported
  without replacing an unrequested episode, then the larger file. Otherwise
  a combined file could rule out the only usable single episode.
- **Samples:** `sample` in the name, or a `Sample/` folder.
- **Extras:** a file in a folder such as `Extras/` or `Featurettes/`, or a
  file whose name ends in a marker such as `-trailer`, `.Featurette` or
  `Deleted Scenes`. The same word earlier in the name is part of the
  title, and a name with an episode number is never an extra. roarr does
  not download or import extras.
- **Movies:** roarr imports the largest video that is not a sample. It
  skips the other videos as extras.
- **Subtitles** prefer a matching video in the same folder. Two seasons
  can both have `01.mkv`, so a loose `01.en.srt` needs a season to choose
  between them. In `Subs/<video>/2_English.srt` the folder names the video
  and the number identifies a track. Explicit episode numbers work even
  without metadata. An unmatched subtitle can accompany a single video
  unless it identifies a different episode.

  roarr reads language codes, English language names and the flags
  `forced` and `sdh`/`cc`/`hi` from the suffix. A standalone name such as
  `Subs/en.srt` also gives the language. An exact match like `It.srt`
  beside `It.mkv` has no language tag.

## Duplicates and upgrades

Before roarr places a file, it looks for existing files with the same
episodes. It checks `library.json` and every folder for the season.
Files that a person, Sonarr or Radarr put there also count. A recorded
file keeps its episode assignments even if the name says otherwise. A
path that was mapped during takeover must still be inside the library
when it is replaced, since the configured roots can change.

An episode selection allows replacement only for those episodes. If a
file for E03 also contains E02 and the library already has an unrequested
E02 from another release, roarr skips the whole file, even at higher
quality. Keeping both would let the new download take over E02's warning
on the show page. If E02 is missing, the pair can fill both gaps.

| Situation | Result |
|---|---|
| Same file (same hardlink) | Skipped: "already in the library". |
| New release is better (resolution, then source, then proper/repack) | Replaced. roarr removes the old video. Its sidecar files (for example, subtitles that you added) stay. They get the new video name only when the new video holds the same episodes; otherwise they keep their old name. A new subtitle replaces an old one with the same name only after the new one is in place. |
| New release is equal or worse | Skipped, unless you selected this release for these episodes. |
| Quality of the existing file is not known (a renamed file) | Skipped, unless you selected the release. |
| The existing file is a multi-episode file that also holds other episodes | Skipped. roarr never deletes episodes that you would lose. |

An upgrade carries forward deletion records only for imported subtitles
that stayed with the video. roarr checks ownership before moving any
sidecars, since a hand-added file can move to a missing subtitle's old path.
Two videos can share a name apart from the extension. A new subtitle
gets a numbered name if another video still owns the original path.

A subtitle that finishes after its video is placed on a later pass, but
only if that video is still the one from the same release. If another
release replaced the video in the meantime, roarr discards the subtitle. If a
subtitle transfer fails, roarr tries again for about one minute.

## Taking over from Sonarr and Radarr

`POST /api/takeover` (Admin → Import → **Take over**) moves a library to
roarr in one background pass, and `GET /api/takeover` shows what it would
move, what roarr still needs, and the progress. It refuses to start while
a needed check fails:

| Check | Needed |
|---|---|
| roarr has a file-backed library | yes |
| Sonarr and Radarr can list their titles | for each connected source |
| qBittorrent is connected | yes |
| Seerr is connected (metadata once Sonarr and Radarr are gone) | yes |
| The TV and movie folders are writable | when Sonarr has shows / Radarr has movies |
| Every Sonarr and Radarr root folder is inside `TV_ROOT` / `MOVIES_ROOT` as roarr sees it | the same |
| roarr sees qBittorrent's download folder (`QBIT_PATH_MAP`) | yes |
| A download can be hardlinked into the library | no: imports copy instead |
| Jellyfin is connected | no |

The pass:

1. Every Sonarr series becomes a title with its ids, name, folder,
   alternate titles, episode list (TVDB numbering, from Sonarr) and
   monitoring: the series flag, and each episode in `Monitor` or `Ignore`.
   Each episode file gets a record, so roarr can upgrade and delete it.
   Its rank comes from the release it was grabbed as (`sceneName`), or from
   Sonarr's quality name, and the record's episodes (not the file name) say
   what a replacement would take away. A show without a TMDB id (Sonarr v3)
   gets one through a Seerr search checked against its TVDB id; one that
   has none is listed, because roarr cannot learn of its new episodes.
2. Every Radarr movie becomes a title the same way.
3. Title folders in `TV_ROOT` and `MOVIES_ROOT` that no title owns are
   identified through Seerr: by a `[tmdbid-N]` tag in the name, or by a
   search whose result has the same name and year. A folder without a year
   needs a name only one TMDB title has. Their videos get
   records. Shows found this way monitor only episodes that air from now
   on, so the takeover does not download a backlog nobody asked for.
4. roarr sets `IMPORT_MODE=native` and `import.standalone`. It saves a
   discovered qBittorrent address and username with that change because
   standalone mode loses the connection that supplied them.

Sonarr and Radarr name paths as their containers see them. roarr tries
the path as it is, then the conversion and verify path maps (`*arr path = roarr
path`). Only unmapped paths can fall back to a location under `TV_ROOT`
or `MOVIES_ROOT` relative to the most specific *arr root. Otherwise a
missing mapped folder could lead roarr to adopt an unrelated file with
the same name. A relative mount needs at least one visible title folder
beneath that root. The local library folder alone would match every root.

When Sonarr or Radarr cannot list its titles or root folders, the
takeover stops and roarr keeps using them. The skipped list records
inaccessible folders, titles Seerr cannot identify and gaps in the file
records of adopted titles.

Only one takeover runs at a time. Each save rewrites all of `library.json`,
so roarr saves Radarr's single list of movies and files in one pass.
Sonarr and folder discovery need requests per title. They save every 64
titles to limit how much work a crash can leave unsaved. Each source
finishes saving before the next starts so the folder scan sees every
claimed title. Cancellation saves the completed titles and stops. A failed
save leaves the previous library intact. Neither case switches the library
to roarr.

While takeover waits for upstreams, normal imports and edits still save
immediately. Each batch merges titles, monitoring and files into the
current library in one save. Existing monitoring and file records stay.
A tracked title with no monitoring at all gets the *arr's, so a rerun
repairs a title that an older takeover stored before it crashed.

`standalone` makes roarr drop its Sonarr and Radarr clients in native
mode, and stop finding them through Prowlarr. Every code path that asks
"is Sonarr there?" then uses the native library, without a branch of its
own. Clearing `SONARR_URL` instead was rejected: Prowlarr's app links would
bring Sonarr back. The takeover still reads the configured or discovered
Sonarr and Radarr, so it can run again. Switching the import mode back to
`arr` uses Sonarr and Radarr again; `library.json` stays.

## Seerr requests

In standalone mode, Seerr has no Sonarr or Radarr to send a
request to, so roarr grabs approved requests itself (`SEERR_AUTO_FETCH` is
on, whatever the setting). Missing clients alone do not enable automatic
downloads because discovery can still add them. After each import roarr
asks Jellyfin to refresh. Seerr marks a request available when its Jellyfin
scan finds the title. Setting that status through Seerr's media API could
mark a whole show complete after importing just one season.

## Finished downloads

An assignment reserves episodes until the torrent or its archives reveal
the actual files. After that, only pending videos count as queued. A pack
can omit an episode, or the importer can skip an overlapping video to
protect a sibling. Once imports finish, each assigned episode must be
on disk. A queued file can still be skipped. A failure with assigned
episodes keeps its retry action past the seven-day history window, since
the download itself can take a week.

qBittorrent can report every file finished before its torrent progress
catches up. Episodes become playable immediately, but roarr keeps polling
until the client confirms completion. An unfinished deselected file allows
the import to finish without claiming that the torrent reached 100%.
The minute poll records completion if qBittorrent reports it later.

A download hardlink costs no extra space until the library replaces or
deletes its copy. Native imports therefore keep a cleanup record until
seeding stops, even past the seven-day history window. The minute poll
removes the torrent and its data through qBittorrent after a successful
import. Active seeds and unfinished packs stay. Cleanup retries client
errors and survives restarts.

A duplicate grab can recategorize an existing torrent. Only a successful
lookup showing no matching torrent before submission enables cleanup.
The original category and addition time distinguish that download from
later grabs. Changing the default category leaves earlier jobs alone.
Because qBittorrent removes the whole payload, including skipped files,
cleanup also requires separate download and library directories.

## Path mapping and hardlinks

qBittorrent reports paths from its own container. `QBIT_PATH_MAP`
changes them to paths that roarr can read, for example
`/downloads=/data/torrents`. The longest matching prefix applies. Windows
paths (`D:\Torrents=/mnt/t`) also work. A finished episode of an unfinished
pack can still live under `download_path` while `save_path` contains a
different release with the same name. roarr prefers the active folder,
checks the expected length before verification, and waits for qBittorrent
to drop `.!qB`. A delayed rename does not spend the file's retry budget.

`VERIFY_PATH_MAP`, `TRANSCODE_PATH_MAP` and the remote path mappings read
from Sonarr and Radarr go through the same mapper (`importer.PathMap`), so
these rules hold for all of them. Three hand-written mappers had drifted:
one took the first match instead of the longest, and two missed a drive
letter in another case.

A hardlink is only possible when the source and the destination are in
one filesystem and in one Docker bind mount. roarr falls back to copying
only across filesystems or when hardlinks are unsupported or forbidden.
A full disk or exhausted quota during video import leaves the job pending
for another attempt once a minute, even after a restart. A copy would need
more space and could turn a temporary problem into a permanent duplicate.
roarr writes a copy to a hidden temporary file and then renames it so
Jellyfin never sees part of a file.

## Interrupted imports

The library, the files and the download job cannot share one atomic save.
Before copying, roarr records a private staging directory on the library
filesystem so it can reclaim space from an interrupted copy. Before any
visible rename, a small journal beside `library.json` names the staged
files, the sidecars that follow an upgrade and the originals to move
aside. A move keeps the download until the
library save succeeds so a failed save can restore the original files
without copying data back across filesystems. If source removal fails,
the record retains the actual hardlink or copy method.

The importer saves video and subtitle ownership together. A returned
error reverses the renames. After a process interruption the same
placement can finish the renames and discard its own backups. Device,
inode, size and modification time distinguish those files from another
file that took the same name. A changed file stops recovery. Native video
conversion supplies both file identities so the record can follow a
verified conversion and still accept late subtitles.

When only `native.json` is behind, the library record identifies the title,
release, torrent and relative paths that supplied the video and each new
subtitle. The relative paths survive a change of download folder and keep
two English tracks distinct. Replay checks the installed files before
looking for the download. This avoids a second copy, a second hook call or
a dependency on an already moved source. After-import hooks run after the
journal is cleared. A crash in that last gap can miss a notification.

## Hook points

The importer runs hooks around each file (`importer.Hooks`): before-import
hooks can refuse or postpone it, after-import hooks see it once it is in
`library.json`. `App.importHooks` registers two at startup, before the
import loop starts. They give native imports what arr mode gets from
polling Sonarr and Radarr, which see nothing of a native import.

- **Verification, before the import.** Each finished video is checked
  before the importer can move an existing file aside. One pack can hold
  both a playable episode and an audio-only file. Checking on placement
  lets the first episode play while the others download and keeps an
  unchecked sibling from inheriting its verdict. Only planned videos
  reach this hook, so it uses their local paths and matched subtitles.
  - A failure stops the release and starts [replacement](#failed-downloads-and-the-blocklist).
    Previously imported episodes stay. Warnings and optional picture
    skips allow import. A dismissal covers only the selected video.
  - A skipped stream probe leaves the file pending. This wait is visible
    in Downloads and survives the import timeout because a missing tool
    says nothing about the media. See [verification](verify.md) for
    rechecks after cleanup.
- **Conversion, after the import.** The library file goes to the same
  transcode queue as an import from the Sonarr/Radarr history, so the
  same rules decide if it is converted. The converter keeps the path, so
  `library.json` stays correct.

Rules for a hook:

- Before-import hooks run in sequence. The first error stops the import.
  An error that wraps `importer.ErrRetryLater` keeps the file pending. One
  that wraps `importer.ErrBadRelease` (`importer.BadRelease`) fails the
  whole download, which is then replaced.
- After-import hooks run on the import loop, before the Jellyfin refresh,
  and must return quickly. A hook that moves or renames the file must
  update the store (`Store().Put/Forget`).
- roarr recovers from a panic in a hook and writes it to the log.

## Endpoints

| Endpoint | Change |
|---|---|
| `POST /api/grab` | The same request. In native mode the result has `"via": "roarr"`. |
| `GET /api/live` (activity message) | Adds rows with `"source": "roarr"` and `id` `roarr:<hash>`. TV rows have a `watch` object for each episode, in the same format as watch-first jobs. |
| `POST /api/activity/{hash}/replace` | Looks up the native job’s original movie or episodes before a manual retry. An incomplete lookup leaves the download intact. A successful lookup lets roarr remove and blocklist the release before searching for a replacement. Imported files stay. |
| `DELETE /api/activity/roarr:<hash>` | Removes the torrent and its data from qBittorrent and forgets the job. Library files stay, because they are hardlinks or copies. |
| `GET /api/imports` | Shows the native settings, all jobs with the placement and errors of each file, the tracked titles, the imported files, the blocklist and the takeover progress. `?title=tv:tmdb:1399` shows the files of one title. |
| `GET /api/imports?summary=1` | Admin polls every four seconds. To avoid sending the library each time, this returns `fileCount`, the 12 newest job summaries, the mode, standalone flag, blocklist and takeover progress. |
| `GET /api/status` | Adds `importMode`, `standalone`, `seerrAutoFetch` and `library` (`{"tv":"roarr"\|"sonarr","movie":"roarr"\|"radarr"}`: who keeps each kind). |
| `GET /api/blocklist`, `DELETE /api/blocklist/{id}` | New. The blocklist. |
| `GET /api/takeover`, `POST /api/takeover` | New. See [Taking over](#taking-over-from-sonarr-and-radarr). |
| `GET /api/tv/tvdb/{tvdb}?tmdb=`, `GET /api/movie/tmdb/{tmdb}` | When Sonarr/Radarr are not configured, these use TMDB through Seerr. Before, they returned an error. |
| `PUT /api/settings` | When the request has no `import` object, the stored import settings stay. |
| `GET /api/live`, `GET /api/tv/{id}`, `GET /api/movie/{id}` | Without Sonarr/Radarr: titles from `library.json` (see [Native library](#native-library-no-sonarrradarr)). An unknown id gives 404. |
| `POST /api/tv/{id}/episodes`, `PATCH /api/{kind}/{id}`, `POST /api/{kind}/{id}/command/{refresh\|search}`, `DELETE /api/movie/{id}/file`, `DELETE /api/{kind}/{id}` | Without Sonarr/Radarr: delete, monitor, search and remove in the native library. New option `removeTorrent`. A quality profile change gives an error. |
| `POST /api/grab` | In the native library, `seriesId`/`movieId` in the result is the library id of the title. |

## Limitations

Native mode does not do these things yet:

- **Quality profiles.** The native library has no quality profiles.
  Release choice uses the release preferences in Settings. A profile change
  gives an error.
- **Mixed setups.** In native mode with Sonarr (or Radarr) configured and
  no takeover, that kind of title stays in Sonarr (or Radarr). Titles that
  roarr imported but that Sonarr/Radarr do not know are not in the library
  list.
- **Usenet.** Native mode handles torrents only. Use `arr` mode for usenet.
- **Seerr requests** use the last seven days of changes. Seerr exposes
  modification time, so a late approval or another edit to an old
  approval can bring it into this window. If no indexer answers and no
  grab was attempted, roarr retries. A successful empty search counts
  as an answer. Separate 4K editions stay with Seerr because roarr
  cannot target a second library or quality profile for the same title.
- **Monitoring.** roarr has no RSS sync and no calendar.
- **Split ZIP** (`.z01`): see [Archives](#archives).
- **Multi-part movies** (`CD1`/`CD2`): roarr imports only the largest
  part.
- **Numbering differences.** TMDB episode order can be different from
  scene/TVDB numbering (some anime, changed season splits). A refresh
  keeps the stored numbers when TMDB lacks an episode that has a file, and
  then adds only episodes that air after the last stored one, numbered as
  TMDB numbers them. A show first grabbed with TMDB-only metadata has no
  TVDB numbers to keep, so its files can still go to the wrong episode;
  check `GET /api/imports`.
- **Several root folders.** A takeover keeps only titles inside `TV_ROOT`
  and `MOVIES_ROOT`. Titles in other Sonarr or Radarr root folders are
  skipped.
- **Quality comparison** uses only the release name (resolution, source,
  proper/repack). It does not read the media (codec, bitrate, audio) and
  does not use custom formats.
- **Season packs that finish while roarr is stopped:** roarr imports them
  at the next start. Torrents that you add to qBittorrent outside roarr
  are ignored, also when they are in the `roarr` category.
