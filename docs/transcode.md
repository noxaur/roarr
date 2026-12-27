# Transcode

`internal/transcode` converts imported files to AV1 in the background. The
queue is fed by the import history of Sonarr and Radarr and, for native
imports, by the after-import hook. One rule shapes it: the original is the user's file, and no failure, crash or
race may lose it or a file that replaced it.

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
change in video size, even when another link keeps the old data on disk.

The proof is missing on filesystems without hard links, where the
result is renamed in and the temporary name is gone with it. Recording the
result's identity in the state file before each swap would cover that, and
was rejected: it adds a write and a persisted field for a crash inside a
window of two system calls on a minority of filesystems, and the fallback
loses nothing.

Leftovers are looked for only beside the files of jobs in the state file.
Scanning the libraries was rejected: it costs a walk of every media folder
at each start, and a swap can only have happened to a file that has a job.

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

Pause and the schedule suspend ffmpeg where it is, so no work is lost. Where
a process cannot be suspended, it is stopped and the job is queued again
rather than left running through the hold.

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
