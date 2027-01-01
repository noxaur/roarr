# Transcode

`internal/transcode` converts imported files in the background. The
queue is fed by the import history of Sonarr and Radarr and, for native
imports, by the after-import hook. One rule shapes it: the original is the user's file, and no failure, crash or
race may lose it or a file that replaced it.

## Hardware selection and admission

Software AV1 remains a separate policy. Existing users chose its quality
settings, and losing a device must never start an expensive CPU conversion.
A codec preference is a playback limit. Within that limit, try NVDEC to
10-bit AV1 NVENC (P5 HQ, VBR CQ 33), VA-API HEVC Main (CQP 23, compression
level 7), then low-power VA-API H.264 High (CQP 24). The first two favour
storage savings and the last preserves compatibility with AVC clients.
All three keep frames on the device. A list of compiled encoders cannot
prove driver access, a supported input surface or a usable output. A tiny
generated AVC clip exercises the real path and an independent decode.
The choice lasts until a mode change, re-enable or restart.

The trials behind these settings only support automatic use on progressive
8-bit SDR AVC. A successful encode could silently flatten HDR or discard
side data. The hardware path limits itself to one Matroska picture with
copyable audio and subtitles. Other containers and layouts need separate
preservation checks. Shared hardlinks cost extra blocks while the original
is seeded, so hardware jobs check link count before work and again after
moving the original aside.

The native after-import hook runs before a torrent finishes seeding. A
permanent skip at that point would rule out nearly every hardlink import.
For a recorded native hardlink, the existing queue checks can read the
link count from the same file metadata used to check for removals. This
keeps the worker free until the library has the only link, even across
a restart. A qBittorrent acknowledgement alone cannot tell us when the
download link is gone because deletion is asynchronous.

A fixed amount of sampling costs too much on short clips. For long titles,
video track statistics or three bounded packet reads can rule out compact
AVC before encoding. The early cutoff of 0.07 video bits per pixel per
frame stops scaling at 1080p and 24 fps, since larger or faster pictures
may need proportionally fewer bits. Container bitrate would mistake extra
audio for expensive video. Each independent encode covers four seconds from the
keyframe actually reached. Presentation timestamps and frame counts must
agree even when packets arrive out of order. Estimate the whole-file saving
as the fractional reduction in summed video packet bytes times the video
share of the source, reserving space for copied tracks. When a sparse
subtitle has no size and misses every window, use the declared or sampled
video rate to limit that share. Missing evidence,
irregular cadence or a growing sample stops the job. This avoids a full
preflight read on network storage. The forecast needs more margin than
the final size check because a few scenes can miss expensive credits.
Neither check establishes perceptual transparency.

Timestamp passthrough with the input time base avoids rounding frames to a
nominal cadence. During the full encode a second FFmpeg output streams
checksums, codec data and timestamps of copied packets into a digest. Only
picture timestamps need sorting, because codecs can reorder frames. Only a
candidate worth keeping is read back for comparison, avoiding a second
source read. Matroska track statistics describe the old bitstream, so
the encoder clears them and the muxer calculates a new duration.
The picture needs the selected profile, geometry, timing and colour, plus
successful decodes at the beginning, middle and end. Tags, dispositions
and chapter contents must survive. A failure leaves the source in place.

## Catching up on imports

Sonarr and Radarr number imports independently on each server. A cursor
includes a digest of the service's base URL, so changing addresses starts
at the newest import without replaying the library. Rotating an API key
keeps the cursor. A replacement behind the same URL is indistinguishable
from the original server.

The first successful poll binds older cursors to the current address.
Only an explicit empty history can start at zero. Treating a missing list
as empty would queue old imports when the server recovers.

Each service's new imports share one queue save. Saving after every file
rewrites the growing queue for each episode of a pack. Workers see the batch
only after the save succeeds, so a failed save can leave the cursor in place
and retry the whole batch. Each cursor is saved before polling the next
service, since a stalled request could otherwise leave completed work to
replay on restart. Native imports have no history to replay, so a failed
save leaves their jobs in memory. The scheduler retries even when paused
and holds new conversions until the queue is on disk. Otherwise a crash
during a swap could leave a backup with no record to recover it from.
Unreadable queues block writes. Invalid JSON and null entries are kept
aside for recovery before a new queue can replace them.

An import reported during a conversion can be an upgrade at the same path.
The worker checks the file again when it exits. It queues a replacement
only if the path no longer holds the input or the result it installed.

## Keeping the queue current

Pause holds encoding. Imports and removals still arrive, so waiting for
the next encode to discover missing files would leave stale jobs on title
pages indefinitely. After swap recovery, a separate worker checks a
rotating batch of up to 64 queued paths every 15 seconds. Slow storage
stays off the scheduler and the status request path. A new import or
attempt invalidates any outstanding observation of that path.

Two passes must find the entry absent in the same accessible directory,
with no swap backup. A broken link or a changed or inaccessible parent
leaves work waiting. At startup, an unmounted library can still contain
marker files. If the parent itself is a configured root, require a video
in a bounded sample of its entries before trusting an absence there.
Native deletion supplies direct evidence even when it prunes the parent.
Saving that evidence before waiting for a worker to exit lets crash
recovery finish the cleanup. Confirmed removals become skips. They age
out first at the history limit so a backlog cannot bury earlier errors
or displace records needed for recovery. Lifetime savings are independent
of history retention.

Admin's summary and title indicators show only pending jobs. The full
response retains history, fetched when requested. A pause or resume
supersedes earlier polls so a delayed response cannot undo the user's
action on screen. The manual hold is independent of playback and schedule
holds, which can still prevent work after Resume.

## The swap: move aside, link in, delete last

A plain rename of the result over the original was rejected. Sonarr and
Radarr can replace the file at any moment, for example with an upgrade, and
a rename would silently overwrite whatever is there by then.

So `swap` first moves the original aside to a hidden backup next to it and
checks that the file it moved is the very file that was encoded (same file,
size and modification time). If it is not, the newer file goes back
untouched. The result is then hard-linked to the path, which fails rather
than overwrites when a file has appeared in the gap. The backup is deleted
only once the result is in place.

- No hard links (SMB, exFAT, some FUSE): the result is moved in with a
  rename that refuses to overwrite. Where the platform has no such rename,
  the job fails and the original is put back, or kept as the backup when
  that cannot be done safely either. A check followed by a plain rename was
  rejected: a file can appear between the two.
- The backup can never be put back over a newer file. Then both are kept and
  the job's message names the backup.
- The backup move refuses to overwrite an existing backup. Where that
  rename is unavailable, roarr reserves its private backup name with an
  exclusive create before moving the original over the reservation.
  Linking the original and unlinking its name could delete an upgrade
  imported between those calls. A crash with only the empty reservation
  leaves the original in place and blocks conversion until manual cleanup.

## Recovery after a crash

Between moving the original aside and linking the result in, the path is
empty. If roarr dies there, `Loop` repairs it before it starts any job:

| On disk | Action | Why it is safe |
| --- | --- | --- |
| Backup, nothing at the path | Put the backup back, without overwriting | The original is the only copy |
| Backup, and the temporary file is a hard link of the file at the path | Delete the backup, finish the job | Only `swap` links the temporary name to the path, so that file is the result |
| Backup and the path are the same file | Delete the backup | A restore by hard link was cut short, the backup is a second name |
| Backup, and any other file at the path | Keep both, fail the waiting job | It may be the result, or a file Sonarr/Radarr put there |

Cleanup removes the backup first. If that fails, the job reports the
backup path and keeps the temporary link as proof for the next restart.
The installed result still needs a library rescan. Savings measure the
change in whole-file size, even when another link keeps the old data on disk.

The proof is missing on filesystems without hard links, where the
result is renamed in and the temporary name is gone with it. Recording the
result's identity in the state file before each swap would cover that, and
was rejected: it adds a write and a persisted field for a crash inside a
window of two system calls on a minority of filesystems, and the fallback
loses nothing.

Leftovers are looked for only beside the files of jobs in the state file.
Scanning the libraries was rejected: it costs a walk of every media folder
at each start, and a swap can only have happened to a file that has a job.

The two metadata checks and one removal attempt per queued episode can each
cost a round trip to network storage. A complete, bounded directory listing
can rule out both swap names for regular files it shows. Any dotfile triggers
the usual checks so case folding cannot hide a swap. Missing paths always
get checked directly, even if the backup was absent from the listing. Small
batches, read errors and oversized directories also use the direct checks.

Only a regular file at the library path can prove a hard link. A symlink
can depend on the backup or temporary name. Even without a backup, recovery
and the next conversion must keep a temporary file that the library link
still needs. A library can be offline at startup, so a cleanup error alone
leaves the job queued until it can try again before encoding.

## Shutdown

- Before the swap, a cancelled context puts the job back in the queue at
  every step. A shutdown is not a failure of the file, and a failed job
  does not run again by itself.
- The swap is never interrupted. `Loop` returns only after running jobs have
  returned, and `main` waits for it, so the process does not exit between
  the two renames. Jobs stop quickly because ffmpeg dies with the context.

## Holding a running job

One hardware worker limits competition for the video engine. CPU niceness
alone cannot protect playback. When Jellyfin can report sessions, playback
and a failed session check both use the existing pause and schedule hold.
A suspended encoder can retain an open handle to a deleted or replaced
file. Periodic checks and a final check before resuming compare its input
with the current path using the same identity test as the swap. If that
fails, the worker stops and cleans up before the path is eligible again.
This keeps a replacement from inheriting stale progress or output.
Timed trials and samples would expire
while suspended, so they restart, as do jobs on platforms without process
suspension. Playback is checked again after detection because an import
can arrive while the trial runs.

## Tools and the probe

ffmpeg and ffprobe are looked up once, by `verify.FindTools`, and the same
pair is given to both packages, so `FFMPEG_PATH` and `FFPROBE_PATH` apply to
conversion and verification alike. The reasons for the shared probe are in
[verify.md](verify.md). The decisions on a probed file (`Skip`, `Verify`,
`BuildArgs`) stay here.

FFmpeg's default MP4 writer drops custom keys. Its keyed writer (`mdta`)
omits attached covers and hides ordinary tags from readers that expect
iTunes fields. Both formats can report identical tag names in ffprobe.
Reading the MP4 metadata handler lets roarr use the keyed writer only for
keyed sources without artwork. If a container tag reported by ffprobe
changes or disappears, roarr keeps the original. Only the muxer's brand,
version and encoder fields are allowed to change.
