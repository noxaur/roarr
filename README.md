# roarr

Pick a movie, a season or just the episodes you're missing. Press **Get**.
roarr searches your indexers in parallel and picks the best releases.
Watch the first episode in Jellyfin while the rest of the season downloads.

## Quick start

No Sonarr or Radarr required. [Already have a media server?](CONFIGURATION.md#existing-apps)

On Linux with Docker Compose v2, save [the Compose file](docker-compose.native.yml)
as `compose.yaml` in an empty folder. Open Bash in that folder as the user
who owns your media.

```bash
mkdir -p -m 700 config/{roarr,jellyfin,seerr,prowlarr,qbittorrent} cache
mkdir -p -m 700 data/downloads data/media/{tv,movies}
test -e .env || printf 'PUID=%s\nPGID=%s\n' "$(id -u)" "$(id -g)" > .env
docker compose up -d
```

<details>
<summary><strong>First run — set up Jellyfin, Seerr, Prowlarr and qBittorrent</strong></summary>

Open these on the Docker host or through an SSH tunnel.

1. [Jellyfin](http://localhost:8096) — Create an admin. Add shows at `/data/media/tv` and movies at `/data/media/movies`. Create a key under **Dashboard → API Keys**.
2. [Seerr](http://localhost:5055) — Choose Jellyfin, enter host `jellyfin` and port `8096`, then sign in as that admin. Select your libraries and skip Sonarr and Radarr. Copy the API key from **Settings → General**.
3. [Prowlarr](http://localhost:9696) — Set a login, add a torrent indexer and copy the API key from **Settings → General**.
4. [qBittorrent](http://localhost:8080) — Sign in as `admin` with the temporary password from `docker compose logs qbittorrent`. Change the password and save downloads to `/data/downloads`.

</details>

Sign in to [roarr](http://localhost:3847) with your Jellyfin admin.
Save the three API keys and your qBittorrent login in **Admin → Connections**.
Press <kbd>/</kbd> to find your first title.

[Set up GPU conversion](CONFIGURATION.md#video-conversion) ·
[Update roarr](CONFIGURATION.md#image-updates) ·
[All settings](CONFIGURATION.md#settings)
