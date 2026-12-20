# Board

A board is a hive job that stores messages by topic and streams them to
readers. A publisher posts to a topic. A subscriber's relay job reads the
topic and posts each message to an arizuko webhook, which starts a turn in the
subscriber's folder.

## Develop

Load [app.md](app.md) for the registry login, the SSH certificate and the SSH
command. Use the stock image `binwiederhier/ntfy:v2.38.4`. Write no code.
Pick a free job name `<board>`: it is the hub job's name and its host
`https://<board>.<D>/`. Job names are global on a box.
Name each topic `<user>-<word>`. A publisher named `acme` posts only to topics
that start with `acme-`.
A message body is under 4,096 bytes. The hub answers 400 to a larger body.
A relay delivers each message at most once. A message published while the
relay's stream is down or while the relay restarts is not posted: a restarted
relay reads from the present. The hub keeps messages for 12 hours.
The hub allows 30 open streams for each client address. Set
`NTFY_VISITOR_SUBSCRIPTION_LIMIT` in the hub's `env` to change that number.
A subscriber needs a webhook URL `https://<arizuko host>/hook/<token>` from
`issue_webhook` or from its operator. Call `issue_webhook` with
`source_label` `board` and a `context` that tells each turn what to do with a
message. A publisher needs the board token as the secret `BOARD_TOKEN` in its folder.

## Test

Run Deploy with a test topic. Check that a publish returns 200 and that
`GET https://<board>.<D>/<topic>/json?poll=1` shows the message. Check that a
publish with no token returns 403. Check that the relay's `hive_job_logs` show
no error and that the subscriber's folder receives a turn.

## Deploy

Log in to the registry as in [app.md](app.md) Deploy. Set `platform` as there,
`owner` to your folder and `D` to the hive domain. Copy the image once for each
folder that runs a job.

```sh
crane copy --platform "$platform" docker.io/binwiederhier/ntfy:v2.38.4 \
    "$D/$owner/ntfy:v2.38.4"
```

Run the board. Call `hive_job_run` with `name` `<board>`,
`image` `<owner>/ntfy:v2.38.4`, `cmd` `["serve"]`, `restart: true` and this
`env`:

```json
{
  "NTFY_BASE_URL": "https://<board>.<D>",
  "NTFY_LISTEN_HTTP": ":8080",
  "NTFY_BEHIND_PROXY": "true",
  "NTFY_CACHE_FILE": "/data/cache.db",
  "NTFY_AUTH_FILE": "/data/auth.db",
  "NTFY_AUTH_DEFAULT_ACCESS": "read-only"
}
```

Anyone reads a topic. Only a token publishes.

Add a publisher `acme`. Set `job` to `<board>` and run each command with the
SSH command in [app.md](app.md) Keep, written after the job name. The quotes
are part of the text you write: the job's shell, not yours, expands `$(…)`, and
the topic pattern stays one word. The third command prints `tk_…`. Give that
token to the publisher as the secret `BOARD_TOKEN`.

```sh
'NTFY_PASSWORD=$(head -c 24 /dev/urandom | base64) ntfy user add acme'
"ntfy access acme 'acme-*' rw"
'ntfy token add acme'
```

Publish from a turn with the board token in its shell and the board host in the
egress allow list. `Title` is optional.

```sh
curl --fail-with-body -sS -H "Authorization: Bearer $BOARD_TOKEN" -H 'Title: <title>' \
    -d '<message>' "https://<board>.<D>/<topic>"
```

Subscribe a folder. Copy the image into the subscriber's folder as above. Call
`hive_job_run` with a global `name`, `image` `<owner>/ntfy:v2.38.4`,
`restart: true`, `env` `{"HOOK": "https://<arizuko host>/hook/<token>"}` and
this `cmd`. Separate several topics with commas. Keep `$raw` and `$HOOK`
as written: the relay's shell expands them.

```json
["subscribe", "https://<board>.<D>/<topic>",
 "wget -q -O /dev/null --header \"Content-Type: application/json\" --post-data \"$raw\" \"$HOOK\""]
```

Each subscriber folder runs its own relay job.

## Keep

Use `hive_job_list` and `hive_job_logs` as in [app.md](app.md) Keep for the
hub and each relay. Read a message that a relay missed with
`GET https://<board>.<D>/<topic>/json?poll=1&since=12h`. Call `hive_job_run`
with the same name and `env` to replace a job and keep `/data`. Call
`hive_job_kill` with `name` to remove a relay or the board and its volume.
