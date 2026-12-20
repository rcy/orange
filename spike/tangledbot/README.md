# tangledbot spike

A throwaway Go program that acts as a bot account on a Tangled repo. It
watches open tickets assigned to the bot and echoes every comment the
owner posts. Nothing on Tangled's side is self-hosted:

- the repo lives on Tangled's hosted knot,
- the bot account lives on a hosted PDS (Bluesky or tngl.sh),
- this program runs locally and acts as the bot.

It is its own Go module, so orange's dependency-free `go.mod` is untouched.

## Setup (manual)

1. Create the bot account on bsky.social or tngl.sh. In its settings,
   create an **app password**.
2. Sign in to tangled.org once as the bot, so its Tangled profile exists.
3. As yourself, create a test repo (default hosting) and add the bot as a
   collaborator (Settings → Access).
4. Open an issue and assign it to the bot.

## Run

```sh
cd spike/tangledbot
export TANGLED_BOT_HANDLE=yourbot.bsky.social
export TANGLED_BOT_APP_PASSWORD=xxxx-xxxx-xxxx-xxxx

# go/no-go: one authenticated write, read back through bobbin
go run . -repo you.bsky.social/test-repo -probe

# echo loop (Ctrl-C to stop)
go run . -repo you.bsky.social/test-repo
```

- `-owner` defaults to the repo owner: only their comments are echoed.
- `-v` also logs every poll.
- `-interval` sets the poll interval (default 5s).
- `-state` sets where handled comments are recorded
  (default `.tangledbot-state.json`).

The first time the bot sees a ticket, the comments already there are
marked as seen, not echoed.

Live test of the read path (no credentials needed):
`TANGLEDBOT_LIVE=1 go test -run Live -v .`

## How it works

| Step | Service | Call |
|---|---|---|
| Log in as the bot | bot's PDS | `com.atproto.server.createSession` (indigo `atclient.LoginWithPassword`) |
| `owner/name` → repo DID and knot | bobbin (`api.tangled.org`) | `org.tangled.temp.repo.getRepoByName` |
| Open tickets, filtered by `value.assignees` | bobbin | `org.tangled.repo.listIssues?subject=<repo did>&state=open` |
| Comments with their author (`editor`) | bobbin | `org.tangled.feed.listComments?subject=<ticket uri>&order=asc` |
| Service token | bot's PDS | `com.atproto.server.getServiceAuth{aud: <repo did>, lxm: com.atproto.repo.createRecord, exp: +60s}` |
| Write the echo | the repo's knot | `com.atproto.repo.createRecord{repo: <repo did>, collection: org.tangled.feed.comment}`, with the token as Bearer |
| Claim authorship | bot's PDS | `createRecord` of `org.tangled.graph.attestation{subject, change}` |

This is the same flow as sdk-ts (`src/auth/serviceAuth.ts`,
`src/records/cob.ts`, `src/repo/comments.ts`).

## Findings

Verified against live data (tangled.org/core):

- Repo resolution, ticket listing (raw records, including `assignees`),
  and comment listing with `editor`, `subject` and `replyTo` all work
  without authentication.
- The repo's knot is `knot1.tangled.sh`. A ticket's at-uri is
  `at://<repo did>/org.tangled.track.ticket/<number>`.

Still to verify with the probe:

- [ ] Does the knot accept the bot's service token (`aud` = repo DID)?
- [ ] Does createRecord return `x-tngl-change`, or is the
  `listRecordVersions` fallback needed?
- [ ] Is the attestation needed for the comment to show as the bot in the UI?
- [ ] How long does bobbin take to index the bot's comment?
- [ ] Can the bot comment as a non-collaborator under the default
  `anyone` policy?

## Carries over to orange

- One adapter package that holds all Tangled code: reads through bobbin,
  writes through the knot with service auth.
- An event source: polling bobbin is simple and good enough for one
  repo. Later: Jetstream (`wss://index.tangled.network`) or the knot's
  `com.atproto.sync.subscribeRepos`.
- Authorize events by `editor` DID, which covers the trusted-group
  allowlist.
