# Library sync

The browser holds one copy of the library and keeps it current over
`GET /api/library/live` (WebSocket). The server pushes a snapshot on connect
and a patch for each later change; the client never polls.

## Etag

Every library state has an etag over both the items and the error map, so a
change in which services failed is a state change too. Without that, a client
could keep showing "Radarr down" long after Radarr recovered, or miss that it
went down while the items stayed the same.

## Messages

- `current`: the client's `since` equals the current etag. Nothing to send.
- `snapshot`: the whole library and errors, for a client with no etag or an
  old one.
- `patch`: the changed and new items (`upsert`), the removed keys (`remove`),
  and the full current error map. `from` is the etag the client must already
  hold.

A patch is only produced when the etag changes, so a periodic reload that
finds nothing different sends nothing.

## Recovery

Each subscriber has a small buffered channel. If a load cannot queue its patch
without blocking, the subscriber is dropped (its channel closes) and the load
goes on. The client reconnects with the etag it holds: the same etag gets
`current`, an old one gets a `snapshot`.

That is the whole recovery story. There is no replay log: keeping patches
around would add a second source of truth and unbounded memory for a client
that may never return, while a reconnect already rebuilds the state from the
snapshot it needs.

## Rejected alternatives

Polling with ETag/304 was the old design. The 304 saves bandwidth, but any
real change re-ships the whole library, and a 60 s interval always lags the
server. WebSocket patches make the common case small and immediate.

SSE would also carry a one-way stream (`/api/search` uses it). WebSocket was
chosen to leave room for the other polled state (activity, verify, status) to
move onto the same connection, and its default same-origin check covers the
handshake.

## Client states

`connecting → live` on `current` or `snapshot`. A closed socket goes to
`backoff` (1 s doubling to 30 s, reset once live) and back to `connecting`;
`online` or the tab becoming visible skips the wait. A patch whose `from` is
not the held etag means one was missed, so the client reconnects with `since`
and takes the snapshot.

Before its first load the server has no etag and sends nothing on connect: an
empty snapshot would blank a cached shelf. The first patch (`from: ""`) then
resyncs any client holding an etag.

An optimistic local edit clears the held etag, because the copy no longer
matches any server state. The next patch or reconnect replaces it with a
snapshot, so a guessed value can never be saved under a real etag.

## Refresh

`POST /api/library/refresh` kicks the coalesced reload and answers at once.
`?wait=1` reloads synchronously and answers after the patch has been queued to
subscribers, for a caller that wants its own change visible in the UI first.
