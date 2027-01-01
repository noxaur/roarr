# Live sync

The browser holds one copy of the library and keeps it current over
`GET /api/live?since=<etag>` (WebSocket). The server brings the copy up to
date on connect and pushes a patch for each later change. The activity,
verify, status and requests feeds ride the same socket.

## Etag

Every library state has an etag over both the items and the error map, so a
change in which services failed is a state change too. Without that, a client
could keep showing "Radarr down" long after Radarr recovered, or miss that it
went down while the items stayed the same.

## Messages

- `current`: the client's `since` equals the current etag. Nothing to send.
- `snapshot`: the whole library and errors, for a client with no etag or a
  gap the server cannot fill.
- `patch`: the changed and new items (`upsert`), the removed keys (`remove`),
  and the full current error map. `from` is the etag the client must already
  hold.

A patch is only produced when the etag changes, so a periodic reload that
finds nothing different sends nothing.

## Progressive loading

With `stream=1` the server sends local `status` first, so actions on a
preview already know which app manages each title. Snapshots and patches
with more than 64 upserts arrive as ordered `batch` messages. Smaller
updates and `current` stay in one message. Older servers ignore the flag
and older clients omit it.
The first 64 titles fill a screen quickly. Subsequent batches grow fourfold
up to 4,096 titles to share compression work while keeping each write bounded.

On a server's first load, a streaming client with an empty `since` can
also request `preview=1`. The server decodes each Arr list one title at a
time so even a single slow upstream can supply a `preview` after 64 rows.
A shorter list can fill the screen while the other service is pending.
Taking the first available rows in upstream order avoids a second request
or sort. Later refreshes keep the ordinary whole-list decoder because
the browser already has a shelf.

When roarr manages one kind and an Arr server manages the other, up to
64 native titles can fill the preview while the request is in flight.
Their counts come from import records. The single disk scan still runs
after the request so the final update includes edits made during the wait
and corrects counts for files added or removed outside roarr. Disabling
native imports also withdraws the native source, even if no Arr server
replaces it.

The server replays the preview to late subscribers. If its source fails
midstream or the library servers change, empty `items` withdraw it.
Only a complete list can supply rows to the final update, which still
reports failures alongside any healthy sources. Older streaming clients
omit the flag because they only understand consecutive batches.

The preview has no etag and contributes nothing to batch offsets or server
lookups. The combined sort can put those titles anywhere. The browser
paints the first service's titles on the next frame so a combined batch
that arrives in the same frame can take their place without moving links
under the pointer. It keeps local edits visible and skips repeats while
showing the growing prefix, then replaces it with the complete server copy.

Each batch carries `items` and their zero-based `offset`. Only the last
carries `etag` and `errors`. A nonempty `from` and a `remove` list on that
batch make the collected items upserts for one patch. Otherwise they form a
snapshot, including when the first server load publishes a patch from the
empty version. Feed messages are independent of this sequence.

During a cold load the shelf previews a growing prefix in browser sort
order. Waiting for the prefix to at least double bounds the total copying
and filtering work. The preview exposes up to 320 matches while the
order is still changing. Individual titles are actionable. Select all and Invert
wait for the complete library because the preview can omit matches.
An existing shelf remains usable until the whole replacement is ready.
Only complete copies advance the etag or reach storage. A gap or disconnect
discards the partial copy and any edits to its preview.

## Shelf rendering

After the preview, every match has one native link in shelf order.
Replacing distant rows with spacers breaks browser Find and screen-reader
link navigation. Both views keep the same anchors so switching layouts
preserves focus. Find needs selectable text and horizontal scrolling to
reveal a match past the ellipsis. The fallback poster prints the title as
decoration so there is only one text match.

A shared IntersectionObserver defers artwork, check marks and list details.
Each link carries its type, year and status even before those details render.
The grid keeps wrapping episode strips in the layout because their height
depends on the column width. Stable row heights let the browser restore
scroll positions and keep drag selection aligned without measuring rows.

## Recovery

Each subscriber has a small buffered channel. If a load cannot queue its patch
without blocking, the server closes that channel and continues. The client
reconnects with the etag it holds.

The server keeps the latest small patch and a contiguous history of changed
keys and etags. Each upsert or removal costs one of 32 slots. An error-only
change also costs one so a failing service cannot grow the history. Eviction
drops whole changes, and a change over the limit clears the history.

A reconnect with a matching nonempty `since` gets one patch from the first
retained occurrence of that etag. The same shelf can recur after a removal,
so starting later could hide a reused ID. Looking up the keys in the current
index folds repeated edits into their final values in shelf order without
keeping old shelves. If every removed ID has returned, a snapshot clears
cached title details that an upsert alone would leave behind.

The server captures the snapshot and patch under the same lock that registers
the subscriber, so a concurrent load is either in the first reply or queued
after it.

## Rejected alternatives

Polling with ETag/304 was the old design. The 304 saves bandwidth, but any
real change re-ships the whole library, and a 60 s interval always lags the
server. WebSocket patches make the common case small and immediate.

SSE would also carry a one-way stream (`/api/search` uses it). WebSocket was
chosen because its default same-origin check covers the handshake.

## Compression

A full library can exceed the socket's write deadline on a slow link.
When both ends negotiate `permessage-deflate`, roarr compresses messages
of at least 1 KiB so small patches skip the work. Resetting the dictionary
after each message lets the server return the compressor to a pool while
the tab is idle.

## Feeds

Activity, verification, status and pending requests are separate feeds on
the same socket. Each is a full value (`{"type":"activity",...}`, `verify`,
`status` or `requests`), sent once on connect and then only when it changes.

The server polls each feed while at least one tab is connected, and not at
all while nobody watches. Per-tab polling would multiply the same upstream
calls by the number of tabs; one server-side poll serves them all. Activity,
verify and status poll every 2 s. Requests asks Seerr only for its pending
count, every 10 s, and polls at once after an approve or decline: a badge
that lags a new request by a few seconds costs nothing, while a 2 s poll
would load Seerr for it.

`status` is how roarr runs (who keeps the library, import mode, languages),
read from local settings. It leaves out service health: probing six
upstreams every poll would cost far more than the one page that shows it,
so Settings still asks `GET /api/status` when it opens or is told to check.
`requests` carries `pending: null` when Seerr is not set up or not
answering, which hides Requests.

Each subscriber keeps only the newest full value. A slow socket can skip
an intermediate update without losing any state or needing a patch history.

In the browser, activity has its own subscription. Putting each speed change
in the shared React context made React walk even the unchanged download rows
to find consumers. The feed reuses rows by ID when their full JSON matches.
Comparing just progress and status could hide a file error or leave a retry
pointing at the wrong episodes.

Verification can hold a month of checks. Comparing JSON alone would still
copy, sort and encode that history every two seconds. The feed reuses its
last value while the record revision and enabled setting match. Only a
successful poll marks a revision current, so a cancelled poll cannot hide
a change from a reconnecting tab.

## Client states

`connecting → live` on `current`, `snapshot` or a matching `patch`. A closed
socket goes to `backoff` (1 s doubling to 30 s, reset once live) and back to
`connecting`. Going online or making the tab visible skips the wait. A patch
whose `from` differs from the held etag triggers an immediate reconnect.

Before its first load the server has no etag. It withholds snapshots because an
empty snapshot would blank a cached shelf. If the first patch (`from: ""`)
arrives in one message, a client holding an etag reconnects to resync.
A client without an etag treats its upserts as the whole shelf. The server
started empty, so it cannot name removals from an optimistic browser copy.

The shelf updates immediately. The first complete copy goes to storage
at idle. Later saves wait for 200 ms of quiet because even a one-row
patch rewrites the whole shelf, and the tab can go idle between patches.
After two seconds of continuous edits the latest copy gets an idle callback
anyway, with a 500 ms timeout. A reload before the save reconnects with the
previous stored etag.

An optimistic edit clears the browser copy's etag. The socket
keeps the last confirmed copy so one monitoring change need not reload the
whole shelf. A patch from that version can replace or remove every edited
title in one go. The browser applies it to the confirmed copy, so only server
values get the new etag. A gap, an omitted edit or a disconnect still forces
a full refresh. Otherwise an unrelated change could silently undo a pending
edit or leave a guess under a real etag.

## Refresh

When only Prowlarr can supply the library addresses, the first load waits
for its application lookup. Publishing an empty library sooner would clear
a cached shelf. Configured and native libraries can load immediately.
Download client discovery never gates the library.

Each source can still be starting on its first request, even if the other
has already loaded. Waiting for the 90 s refresh would leave titles missing.
Startup failures share six retries with delays doubling from 1 s to 32 s.
A successful list, even an empty one, ends retries for that source. This
keeps healthy servers and native files out of the retry path. Discovery
finishing during recovery adds no extra refresh. The first periodic refresh
ends startup recovery.

`POST /api/library/refresh` kicks the coalesced reload and answers at once.
`?wait=1` reloads synchronously and answers after the patch has been queued to
subscribers, for a caller that wants its own change visible in the UI first.
`POST /api/activity/refresh` and `POST /api/verify/refresh` make their feed
poll now and answer at once; the new state arrives over the socket if it
changed.

## Changing library servers

Sonarr and Radarr assign local IDs independently. When a server changes,
roarr drops its rows before refreshing and rejects late cache writes from
previous connections. A completed refresh supersedes earlier requests still
in flight. Only an explicit empty list clears a healthy server’s last rows.

An open tab can still show the old title. The shelf and title details carry
a `source` derived from the server’s base URL, or `roarr` for native titles.
Management actions echo it so a stale tab gets HTTP 409 before any write.
Older callers can omit it. A replacement at the same URL is indistinguishable.
