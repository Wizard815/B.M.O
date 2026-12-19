# Test plans, the watcher, write-ups and videos

B.M.O can run a saved set of tests on a game when you, an agent or a
Forgejo runner ask, and keep what it saw: a short write-up from a chat
model, a video of each playtest, the to-do checklist, and the notes.

## The models (all optional)

All three are chat models on Argos's `/v1` (`BMO_MODEL_URL`, or
`BMO_VISION_URL` when that is empty). Any model that reads pictures works
best; a text-only model still works (B.M.O retries without pictures).

| Setting | Does | Off when empty |
| --- | --- | --- |
| `BMO_REPORT_MODEL` | Writes up every playtest (levels 1, 2, 3 and 5): a summary, what worked, test fixes, up to 8 notes | no write-ups |
| `BMO_HELPER_MODEL` | Writes to-do lists from what B.M.O sees in the game | defaults to the report model |
| `BMO_WATCH_MODEL` | Picks one follow-up test after a plan run | defaults to the report model; with none, code rules only |

What they can do is fixed in code:

- A write-up only files **notes**: a listed kind and severity, source
  `model`, **unverified** until you press **I saw it too**.
- The helper only gives **to-do lines**. Each line must parse as a to-do
  step, or it is dropped and shown to you with the reason. A `click` on a
  button B.M.O didn't see gets a warning. You still press Run (or a
  plan runs it).
- The watcher only **picks** from `done`, `rerun`, `more_rounds`,
  `advanced`, `vision`, `todo`. Anything else counts as `done`. One
  follow-up per plan run, at most.

Level 4 (an outside agent) writes its own notes, so it gets no write-up.

Tried with Gemma 4 26B (OpenRouter, standing in for Argos) on the demo
game: the to-do write-up said step 4 named a button that doesn't exist and
step 6 checked the wrong value; the button-masher write-up spotted the
coins going below zero. Gemma 3 27B also works but wrote a bad `check`
line once (B.M.O dropped it).

## The write-up

After every playtest B.M.O sends the report model what the bot did (each
step with ✓ or ✗), the numbers, error lines from the game's log, the
challenges, the notes it already has, and the first, middle and last
screenshots. The answer shows in the playtest's list:

```
📝 The tester opened the shop, but step 4 named a button that isn't there.
✓ worked: Opening the Shop menu
🔧 test: step 4: the button 'Buy Item' does not exist; check the name in the Shop UI
The write-up added 1 notes (unverified until you see them too)
```

`🔧 test:` lines say whether a failed step looks like a game bug or a
wrong test line. `"no_report": true` in a playtest request skips it.

## The to-do helper

On a run's page, pick **2 · To-do list**, open **Ask the helper to write
steps**, say what the test should check, and press **Write steps**. It
looks at the game (the same scan as **Look at the game**), a screenshot,
your steps so far and the last to-do run, then fills in the steps box.
Agents use `bmo_todo_help`; the API is `POST /api/runs/{id}/todo-help`.

Run it, read the write-up's `🔧 test:` lines, fix, run again. When it
passes, **Save as game test** makes the `bmo/tests/` file.

## Videos

The runner films each playtest with ffmpeg (640 px wide, 8 frames a
second, `BMO_RECORD_FPS`) and B.M.O copies the file out when the playtest
ends. Watch it under **Past playtests on this run**, or on the Test plans
page. A minute is about 0.1 to 1 MB. Videos are kept with the run's
screenshots (`BMO_KEEP_RUNS`). `BMO_RECORD=off` turns them off.

What goes wrong:

- The runner image needs ffmpeg; an older image has none, so there is no
  video and the playtest goes on.
- Recording costs some CPU (about a tenth of a core at 8 fps).
- In a vision playtest the game is paused while the model looks, so the
  video shows long still parts. That is the pause, not a freeze.

## Test plans

A test plan is a **preset**: which tests run, their settings and the
hardware. It works on any game. You pick the game when you run it.

A new lab starts with four presets (change or delete them like your own):

| Preset | Tests | Hardware |
| --- | --- | --- |
| Quick check | button masher, 20 s | server |
| Full check | button masher, 3 rounds of 20 s, then advanced checks | server |
| Low-end PC check | button masher, 2 rounds of 30 s | low-end |
| My steps | to-do list (you write the steps on Run) | server |

**Run…** opens a small form: the game's repo, branch and folder (or an
exported build). It remembers the last game you used in this browser.

Each test, when ticked in the plan form, shows what it does and its own
settings:

- **1 · Button masher:** seconds and rounds. Works on any game.
- **2 · To-do list:** steps are different for each game. Leave them empty
  and write them on Run, or give the helper a goal ("open every menu") and
  the helper model writes the steps on each run. Steps you type on Run are
  for that run only; the plan stays a preset.
- **3 · Advanced checks:** seconds and the kind of game (auto, menus,
  platformer, topdown, 3d). The game's own tests come from its repo:
  `bmo/playtest.gd`, `bmo/tests/*.gd`, `bmo/replays/*.gd`. So one plan runs
  each game's own tests.
- **5 · A model plays by sight:** a goal, or leave it empty and say it on
  Run.

If a plan is always for one game, open **Always the same game?** and fill
it in; Run starts with it picked.

Each plan run shows, per test: the video, the to-do checklist, the
feedback notes it filed (kind, how bad, what happened, a screenshot you can
click to make bigger) and the model's write-up.

What goes wrong:

- A to-do test with no steps and no helper goal can't run: Run says so.
- A build can only have the button masher and vision tests.
- Videos play in Chrome, Edge and Firefox. Some browsers without H.264
  show a spinner; use **Download the video**.

Pick lists: with `BMO_FORGE_URL` set (Forgejo, e.g. `http://Forgejo:3000`)
the repo box lists Forgejo's repos, and GitHub's too when `github.com` is
in `BMO_GIT_TOKEN_HOSTS`. Picking a repo lists its branches (from git),
the folders holding a `project.godot`, and the Linux `.zip`/`.tar.gz` files
on its last 10 releases. **Type it…** keeps a text box for anything else.
The same lists are on **Start a test run**. Only repos a run may clone
(`BMO_REPO_HOSTS`) are listed. The token goes to the forge only when its
host is in `BMO_GIT_TOKEN_HOSTS`, so add `Forgejo:3000` there.

Running one:

- **Run…** on the Test plans page,
- an agent: `bmo_run_plan` with the plan's name and the game (`repo`,
  `ref`, `path` or `build`; `todo` and `goal` when the plan left them empty),
- a runner, after a push (below),
- the API: `POST /api/plans/{name or id}/run` with
  `{"repo","ref","path","build","todo","goal","by"}`, all optional. With no
  game it uses the plan's own game, or the demo game.

Plan runs wait in one line and start one at a time, only when the server
isn't busy (load per core over 80% of `BMO_BUSY_LOAD`, or all run slots in
use); the list says "waiting" and why. Each one starts a fresh run and
stops it afterwards. Nothing runs on a timer. Plan runs that were waiting
when B.M.O restarted are marked failed; run them again.

A saved plan can't use an upload (uploads are kept 7 days); a run can pass
one as `build`.

## From a Forgejo runner

`scripts/bmo-plan.sh` runs a plan and waits for it. Exit codes: 0 passed
(or only minor and major notes), 1 blocker notes, 2 the lab broke, 3 timed
out (`BMO_WAIT_MIN`, default 60).

```yaml
# .forgejo/workflows/bmo.yml in the game's repo
on: [push]
jobs:
  playtest:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
        with: {repository: Wizard815/B.M.O, path: bmo}
      - run: bmo/scripts/bmo-plan.sh "Quick check" "${{ github.server_url }}/${{ github.repository }}" "${{ github.sha }}"
        env:
          BMO_URL: http://bmo:8070
          BMO_TOKEN: ${{ secrets.BMO_TOKEN }}
```

The runner needs curl and jq, and must reach B.M.O. To test an export the
workflow built, upload it first (`POST /api/builds`) and set
`BMO_BUILD=upload:<id>`. Arguments: plan, repo, ref, folder.
`BMO_TODO` and `BMO_GOAL` fill a to-do test or vision goal the plan left
empty. The summary lists each test's notes.

## The watcher

After a plan run:

1. **Code rules first.** A playtest that broke because of the lab (the
   run didn't get ready, the bot couldn't reach the game, the model server
   didn't answer) is run again on a fresh run, up to **Tries when the lab
   breaks** (default 1). A crash or a game that won't start is the game's
   problem: B.M.O files notes and doesn't rerun.
2. **Then the watch model**, if the plan has **Let the watch model
   add a follow-up test**. It gets the results, notes, challenges and the
   comparison with the run before, and picks one follow-up, which joins
   the line as its own plan run ("by watcher"). `todo` comes with a goal;
   the helper writes the steps first. A follow-up never gets a follow-up.

Every plan run keeps a log of what happened ("↻ the lab broke …
trying again", "👀 gemma picked todo: …").

## API and MCP

| Route | What |
| --- | --- |
| `GET /api/plans` | Plans, the newest 100 plan runs (`runs`), whether the server is busy, the models |
| `POST /api/plans` | Add or change one (`id` to change). Fields: `name`, `repo`, `ref`, `path`, `build`, `exe`, `args`, `profile`, `cpus`, `memory_mb`, `fps_cap`, `tests` (playtest requests), `retries` (-1 = none), `watch`. A to-do test may have no `todo` but a `helper_goal`, or neither (steps on Run) |
| `DELETE /api/plans/{id}` | Remove it; its past runs stay |
| `POST /api/plans/{name or id}/run` | Queue a plan run on a game: `{"repo","ref","path","build","todo","goal","by"}`, all optional |
| `GET /api/plan-runs/{id}` | One plan run: `game`, `result` (queued, running, passed, found, failed), `notes`, `blockers`, `tests` (with to-do `steps`, `video`, `feedback` notes and `writeup` lines), `log`, `watch` |
| `GET /api/repos?q=`, `/api/repos/branches?repo=`, `/api/repos/files?repo=&ref=` | The pick lists |
| `POST /api/runs/{id}/todo-help` | `{"goal","todo"}` → `{"todo","why","dropped","warnings","model"}` |
| `GET /api/runs/{id}/videos/{n}` | A playtest's video (read token works) |

MCP: `bmo_plans` (read), `bmo_run_plan`, `bmo_todo_help`.
