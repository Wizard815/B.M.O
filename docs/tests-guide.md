# Testing a game with B.M.O, on one page

| Level | In five words | What you write | Template |
| --- | --- | --- | --- |
| 1 · Button masher | Presses everything, finds what breaks | nothing | |
| 2 · To-do list | Your exact steps, each checked | a list of actions | [todo.txt](../internal/lab/templates/todo.txt) |
| 3 · Advanced | Deep checks plus your tests | nothing, or `bmo/tests/*.gd` | [game_test.gd](../internal/lab/templates/game_test.gd) |
| 4 · An agent plays it | A smart AI judges, writes feedback | a short brief | [agent.md](../internal/lab/templates/agent.md) |
| 5 · A model plays by sight | B.M.O's own model plays by sight | one goal | [vision_goals.md](../internal/lab/templates/vision_goals.md) |

For every level, the game can also call [bmo_events.gd](../internal/lab/templates/bmo_events.gd)
(an autoload named `Bmo`) so B.M.O checks its numbers: damage, deaths,
shop, doors, goals.

The templates are also on the dashboard (the links under each level), at
`GET /api/templates/<name>`, and over MCP with `bmo_template`.

Games from other engines (Unity, Unreal) or exported Godot games: levels 1,
4 and 5 work on the Linux build, played from outside. See
[builds.md](builds.md).

## Universal or per game

- **Universal, no work:** levels 1 and 3, the preset tests (menus,
  platformer, top-down, 3D) and level 5 work on any Godot game. Level 5
  reads the controls from the game's input map.
- **Per game:** files in the game's `bmo/` folder, for what only your game
  has ("the shop takes the right gold"). Start them from the templates.

## Where things live

| What | Where |
| --- | --- |
| Results (notes, screenshots, numbers) | B.M.O's database, one list per run; each run is compared with the last one |
| Your tests | your game's repo: `bmo/playtest.gd`, `bmo/tests/*.gd`, `bmo/replays/*.gd` |
| Events helper | your game: `res://bmo/bmo_events.gd` as autoload `Bmo` |

B.M.O makes test files for you (**Save as game test**, **Replay test**,
**All replay tests (.zip)**) but never writes into your repo. You, or the
agent building the game, commit them.

## Level 2: actions, not goals

Each line is one thing B.M.O does. "Kill the goblin" is a goal; spell it
out instead:

```text
hold move_right 2
press attack
check Goblin:health <= 0
```

Goals in plain words go to level 4 or 5. **Look at the game** on the
dashboard lists the real button names, actions and values to pick from.

## Level 3: how it finds more

It reads the game's insides, not the picture: animation tracks that point at
bones or nodes that are gone (broken hands), pictures and meshes with no
file, text off the screen or cut off, buttons nothing is connected to,
overlapping buttons, how far the player can walk each way. To go deeper for
one game, add a test in `bmo/tests/` or call `Bmo.damage(...)` and the rest,
and B.M.O checks the math.

## Agents writing tests

The agent building the game uses B.M.O's MCP:

1. `bmo_scan` on a run: the real buttons, actions, player and values.
2. `bmo_template` `game_test` (or the **write_playtest** prompt) for the
   format.
3. Write `bmo/tests/<feature>.gd`, commit, start a run with
   `"playtest": {"level": "advanced"}`, read `bmo_feedback`, fix, repeat.

A to-do list can be turned into a test file with `bmo_todo_to_test`.

## 4 and 5

- **4: an outside agent, over MCP.** Hermes or Claude Code decides each
  move, a few seconds a turn, and writes notes in its own words. Good at
  taste (confusing menus, hard-to-read text), bad at fast action. Its notes
  stay "unverified" until you press **I saw it too**.
- **5: B.M.O's own model, over an API.** Lumine2 sends key presses five
  times a second of game time; the game pauses while it looks. It writes no
  notes; B.M.O's checks do, while it plays. Have the game call `Bmo.win()`
  at the goal and the playtest stops there and says how long it took.
  See [vision.md](vision.md).

Levels 1, 2, 3 and 5 all get a write-up when `BMO_REPORT_MODEL` is set: a
chat model on Argos reads what the tester did, plus three screenshots, and
writes notes (unverified, like an agent's) and `🔧 test:` fixes for failed
to-do steps. The to-do helper writes steps for you, and test plans run a
saved set of tests with one button (or from a Forgejo runner), with a video
of each ([plans.md](plans.md)).

Any level: mark the hard bits with `Bmo.tried/made_it/failed` and B.M.O
says "made it 2 of 14 tries" ([playtest.md](playtest.md#challenges-did-the-jump-work)).
