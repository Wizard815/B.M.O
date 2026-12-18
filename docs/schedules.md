# Schedules, the watcher, write-ups and videos

B.M.O can test a game by itself and keep what it saw: a short write-up from
a chat model, a video of each playtest, the to-do checklist, and the notes.
This page covers the parts that run without you.

## The models (all optional)

All three are chat models on Argos's `/v1` (`BMO_MODEL_URL`, or
`BMO_VISION_URL` when that is empty). Any model that reads pictures works
best; a text-only model still works (B.M.O retries without pictures).

| Setting | Does | Off when empty |
| --- | --- | --- |
| `BMO_REPORT_MODEL` | Writes up every playtest (levels 1, 2, 3 and 5): a summary, what worked, test fixes, up to 8 notes | no write-ups |
| `BMO_HELPER_MODEL` | Writes to-do lists from what B.M.O sees in the game | defaults to the report model |
| `BMO_WATCH_MODEL` | Picks one follow-up test after a scheduled run | defaults to the report model; with none, code rules only |

What they can do is fixed in code:

- A write-up only files **notes**: a listed kind and severity, source
  `model`, **unverified** until you press **I saw it too**.
- The helper only gives **to-do lines**. Each line must parse as a to-do
  step, or it is dropped and shown to you with the reason. A `click` on a
  button B.M.O didn't see gets a warning. You still press Run (or a
  schedule runs it).
- The watcher only **picks** from `done`, `rerun`, `more_rounds`,
  `advanced`, `vision`, `todo`. Anything else counts as `done`. One
  follow-up per scheduled run, at most.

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
ends. Watch it under **Past playtests on this run**, or on the Schedules
page. A minute is about 0.1 to 1 MB. Videos are kept with the run's
screenshots (`BMO_KEEP_RUNS`). `BMO_RECORD=off` turns them off.

What goes wrong:

- The runner image needs ffmpeg; an older image has none, so there is no
  video and the playtest goes on.
- Recording costs some CPU (about a tenth of a core at 8 fps).
- In a vision playtest the game is paused while the model looks, so the
  video shows long still parts. That is the pause, not a freeze.

## Schedules

The **Schedules** page (top right) lists schedules and their runs. A
schedule says what to test (a repo, or a link to an exported build), which
playtests to run in order on one fresh run, and when:

- **every day at** a time (the lab's clock: set `TZ` on the container),
- **every few hours**,
- **after each push**: B.M.O asks git for the branch's newest commit
  every 10 minutes and runs when it changed.

**Only start between** keeps runs to a window (for example 22:00 to
06:00). **Run now** starts it at once, still waiting for a free server.

When it may start:

- One scheduled run at a time.
- Not while the server is busy: load per core over 80% of
  `BMO_BUSY_LOAD`, or all run slots in use. It tries again in 5 minutes
  and says so under **Next**.
- Each scheduled run starts a fresh run and stops it afterwards.

Uploads can't be scheduled (they are kept 7 days); give a link or the repo.

## The watcher

After a scheduled run:

1. **Code rules first.** A playtest that broke because of the lab (the
   run didn't get ready, the bot couldn't reach the game, the model server
   didn't answer) is run again on a fresh run, up to **Tries when the lab
   breaks** (default 1). A crash or a game that won't start is the game's
   problem: B.M.O files notes and doesn't rerun.
2. **Then the watch model**, if the schedule has **Let the watch model
   pick a follow-up**. It gets the results, notes, challenges and the
   comparison with the run before, and picks one follow-up. `todo` comes
   with a goal; the helper writes the steps first. The follow-up waits up
   to 15 minutes for a free server, then is skipped.

Every scheduled run keeps a log of what happened ("↻ the lab broke …
trying again", "👀 gemma picked todo: …").

## API and MCP

| Route | What |
| --- | --- |
| `GET /api/schedules` | Schedules, the newest 100 scheduled runs (`fires`), whether the server is busy, the models |
| `POST /api/schedules` | Add or change one (`id` to change). Fields: `name`, `enabled`, `repo`, `ref`, `path`, `build`, `exe`, `args`, `profile`, `cpus`, `memory_mb`, `fps_cap`, `tests` (playtest requests), one of `every` / `daily` / `on_push`, `from`, `to`, `retries` (-1 = none), `watch` |
| `DELETE /api/schedules/{id}` | Remove it; its past runs stay |
| `POST /api/schedules/{id}/run` | Run it now |
| `POST /api/runs/{id}/todo-help` | `{"goal","todo"}` → `{"todo","why","dropped","warnings","model"}` |
| `GET /api/runs/{id}/videos/{n}` | A playtest's video (read token works) |

MCP: `bmo_schedules` (read), `bmo_todo_help`.
