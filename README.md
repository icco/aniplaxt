# aniplaxt

Receives [Plex webhooks](https://support.plex.tv/articles/115002267687-webhooks/) and records what you watched on [AniList](https://anilist.co). Plex pushes each watch as it happens, so there is no library scan and a watch costs two AniList requests.

Shows are matched with [PlexAniSync custom mappings](https://github.com/RickDB/PlexAniSync-Custom-Mappings), the same files PlexAniSync reads.

## Install

```yaml
services:
  aniplaxt:
    image: ghcr.io/icco/aniplaxt:main
    restart: unless-stopped
    ports:
      - 8080:8080
    environment:
      - WEBHOOK_SECRET=some-long-random-string
      - ANILIST_TOKENS=alice=eyJ...,bob=eyJ...
    volumes:
      - ./mappings:/config:ro
      - aniplaxt-data:/data
volumes:
  aniplaxt-data:
```

Then add `http://<host>:8080/webhook/<WEBHOOK_SECRET>` under Plex Web > Account > Webhooks. Webhooks need Plex Pass on the server owner's account.

## Configuration

| Variable | Default | Purpose |
| --- | --- | --- |
| `WEBHOOK_SECRET` | required | Last path segment of the webhook URL. |
| `ANILIST_TOKENS` | required | Comma-separated `plexuser=token` pairs. Events from other Plex accounts are ignored. |
| `MAPPINGS_FILE` | `/config/custom_mappings.yaml` | PlexAniSync mapping file. Reloaded when it changes. |
| `CACHE_FILE` | `/data/search-cache.json` | Where title search results are kept. |
| `PLEX_URL`, `PLEX_TOKEN` | unset | Plex server address and token, see below. |
| `PORT` | `8080` | Listen port. |

Get an AniList token from the [implicit grant](https://docs.anilist.co/guide/auth/implicit) of an API client you created under AniList Settings > Developer. Tokens last a year, and aniplaxt warns at startup when one is within 30 days of expiring.

Mount the directory that holds the mapping file, not the file itself, so a regenerated file is seen.

## What it does

- `media.scrobble` (Plex sends it at 90% watched) sets the entry's progress to that episode and its status to `CURRENT`, or `COMPLETED` on the last episode of a finished show. Progress is never lowered, a completed entry is left alone, and a rewatch stays `REPEATING`.
- `media.rate` on a movie, season, or show sets the score of the matching entries already on your list.
- Everything else, including specials (season 0), is ignored.

## Matching

1. The mapping file. An entry with a `guid` matches that Plex item only, and an entry without one matches by title or synonym. `season`, `anilist-id`, and `start` mean what they do in PlexAniSync, and `remote-urls` is not followed.
2. Otherwise one AniList title search. A result counts only when a title or synonym matches exactly, ignoring case and punctuation, and it was airing when the episode aired. The answer, including "not anime", is cached, and a miss is retried after a week.

When several Plex seasons map to one AniList entry, such as Dragon Ball Z, the episode number on AniList depends on how many episodes the earlier seasons have and whether Plex restarts numbering each season, so aniplaxt asks Plex. Set `PLEX_URL` and `PLEX_TOKEN` for those shows; without them such a watch is logged as an error and skipped.

## Development

```sh
go test ./...
golangci-lint run
```

Docs: <https://pkg.go.dev/go.icco.me/aniplaxt>
