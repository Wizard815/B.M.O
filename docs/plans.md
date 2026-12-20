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

## Steps for a game (test 2)

When a plan has the to-do test with no steps, **Run…** shows a step
editor for the game you picked:

- **Rows:** each step is an action (click, press, hold, wait, text should
  show, check a value, type, click a spot, mash, screenshot) plus what and a
  value. ↑ ↓ ✕ move and remove them. **Edit as text** shows the same list
  as lines.
- **The game's tree:** B.M.O reads the game's files without running it
  (a shallow clone, thrown away): every scene as a tree, its buttons and
  labels, the input actions in `project.godot`, and the `var`s in its
  scripts. Click a button, a label or a value to add the step.
- **Let the helper write the steps:** say what to test; the helper model
  writes steps from the same tree. Only lines that parse are kept.

What goes wrong: the tree is what's in the files. Buttons made in code,
or text set by a script, don't show; type those. Values are a script's
top-level `var`s, named `Node:var` by the node that has the script.
The demo game is read from `BMO_DEMO_DIR`.

## Notes on a video

Under each video in a plan run: **Add a note at this moment**. The video
pauses, you pick what's wrong and say what happened, and B.M.O keeps the
note with the time and the frame you paused on as its screenshot.
"Tagged in this video" lists them; ▶ 0:32 jumps there. Agents see them in
`bmo_feedback` and `bmo_fix_list` ("tagged at 0:32 in video …" plus the
frame), and the fix list links the time.

## Fix lists

Each finished plan run has a **Fix list**: every note on it (B.M.O's,
the game's, people's and agents'), blockers first, with where, which test,
the screenshot and video-time links, then the write-up's 🔧 lines ("the
test may be wrong, not the game"), then how to check the fix.

- **Show and copy** / **Download .md**: paste it anywhere.
- **Make an issue on the repo**: one issue per plan run, on the game's
  repo. GitHub (`github.com`), GitLab (`BMO_GITLAB_HOSTS`) and
  Forgejo/Gitea (anything else; `BMO_FORGE_URL`'s address when it's that
  host). Needs `BMO_ISSUE_TOKEN` (or `BMO_GIT_TOKEN`) with issue rights,
  and the host in `BMO_GIT_TOKEN_HOSTS`.
- **Send to …**: one button per `BMO_FIX_TARGETS` entry. B.M.O posts JSON:
  `text` (the Markdown, so Mattermost and Slack incoming webhooks work as
  they are), `markdown`, `title`, `plan`, `plan_run`, `game`, `repo`, `ref`,
  `path`, `result`, `items`, `test_fixes`, `dashboard`, with
  `Authorization: Bearer <BMO_FIX_KEY_NAME>` when set. Point it at a Hermes
  Studio hook to hand it to a chat, at UpstreamManager, or at Mattermost.
- **Automatic:** in the plan form, tick where the fix list goes when a run
  finds something.
- **Agents:** `bmo_fix_list` (newest plan run by default), then fix,
  push, and `bmo_run_plan` again.

What goes wrong: target addresses come only from B.M.O's settings, so a
page or agent can't make B.M.O post somewhere else. A target that answers
with an error is logged on the plan run. Notes are text from testers and
models; an agent fixing from the list should treat them as reports, not
orders.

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
| `GET /api/plan-runs/{id}/fixes` | The fix list (`?format=md` for Markdown) |
| `POST /api/plan-runs/{id}/send` | `{"to": "issue" or a target name}` → `{"sent"}` |
| `GET /api/repos/scan?repo=&ref=&path=` | The game's tree from its files (scenes, buttons, actions, texts, values) |
| `POST /api/repos/todo-help` | `{"repo","ref","path","goal","todo"}`: the helper writes steps from the scan |
| `GET /api/repos?q=`, `/api/repos/branches?repo=`, `/api/repos/files?repo=&ref=` | The pick lists |
| `POST /api/runs/{id}/todo-help` | `{"goal","todo"}` → `{"todo","why","dropped","warnings","model"}` |
| `GET /api/runs/{id}/videos/{n}` | A playtest's video (read token works) |

MCP: `bmo_plans` (read), `bmo_fix_list` (read), `bmo_run_plan`, `bmo_todo_help`. `POST /api/runs/{id}/notes` also takes `video`, `video_at` and `frame` (a PNG).
