# Playtests and feedback

Short version: [tests-guide.md](tests-guide.md) (the five levels on one page, with templates).

B.M.O can play a game like a tester and write down what feels wrong, the way
a person would say it: "cramped here", "looks bad", "died too fast",
"glitched here", "the hands are broken", "this button does nothing", "the
health math is off". Every run has a **Feedback** list on the dashboard.
People, agents, B.M.O's bot and the game itself all add to it.

![Feedback on a run](images/feedback.png)

## Kinds of feedback

| Kind | Says | Usual severity |
| --- | --- | --- |
| `crash` | Error or crash | blocker when the game closed, else major |
| `control` | Button or control doesn't work | major |
| `glitch` | Glitch, stuck or fell through | major |
| `animation` | Animation or model broken (hands, rigs) | major |
| `numbers` | Numbers off (health, damage, score) | major |
| `too_hard` | Died too fast or too hard | minor |
| `cramped` | Cramped, no room to move | minor |
| `looks_bad` | Looks bad | minor |
| `slow` | Laggy here | minor |
| `other` | Something else | minor |

Severity is minor, major or blocker. The same note on the same run is filed
once, so running a playtest again doesn't fill the list with copies.

Notes from B.M.O's bot, a test script or the game are checked: B.M.O saw the
problem happen. Notes from an agent are marked **unverified** until a person
presses **I saw it too** (`POST .../notes/{n}/verify`), because a model can
guess wrong.

Each run is compared with the last run of the same repo and folder: notes
marked **new** weren't there before, and the line under the list says which
of the bot's old notes are **gone** (fixed, or at least not seen this time).

## The simple way

1. Start a run with **Playtest right away** set (Advanced is the default).
   Over MCP: `bmo_start_run` with `"playtest": {"level": "advanced"}`.
2. Read the Feedback list when it's done. That's it.

The advanced level also runs a **preset test** that fits the game, and every
test the game ships in `bmo/tests/`. Nothing in the game has to change for
the first two; the game's own tests are there when you want more.

## Preset tests

Ready-made tests for common kinds of game. `preset: auto` (the default)
picks one from what the scan sees: no player means `menus`, a 3D player
means `3d`, a player whose script reads like a side view (gravity, jump,
`is_on_floor`) means `platformer`, anything else `topdown`.

| Preset | Checks |
| --- | --- |
| `menus` | Opens each screen from the buttons and checks there's a way back (a Back button or Escape) |
| `platformer` | Jump lifts the player and lands again, running right makes progress, and falling through floor that is drawn but has nothing solid under it |
| `topdown` | Walks a square and ends near the start, tries the action buttons |
| `3d` | Walks forward, mouse look turns the camera, jump, not falling forever |
| `none` | No preset test |

The presets live in `internal/lab/presets/`; they're ordinary playtest
scripts, so they're also good examples to copy.

## The demo games

The runner image carries a demo game with bugs on purpose. `main.tscn` (the
default) has a dead Shop button, a broken hand animation, a cramped start,
an off-screen tip and a health bug. `platformer.tscn` (pass `scene`) has a
gap in the floor you fall through, boots you can buy without the coins, and
a door that opens without its key.

## The game's own tests

Put test scripts in the game and every playtest (basic and advanced) runs
them, each on a fresh start of the game:

- `res://bmo/playtest.gd`: one main script
- `res://bmo/tests/*.gd`: as many as you like (up to 20)
- `res://bmo/replays/*.gd`: replay tests (below)

They're written like the scripts under [Playtest scripts](#playtest-scripts).
The demo game has `bmo/tests/hits.gd`, which checks that each hit takes 10
health and catches the demo's health bug.

**Let the agent that builds the game write them.** The MCP prompt
**write_playtest** (argument `what`, the feature it just made) asks the agent
to write a `bmo/tests/<feature>.gd` for it, run a playtest, and fix what
B.M.O finds. So every new feature comes with a test, and later playtests
catch it breaking again.

## Replay tests

Notes from pressing buttons and from mashing carry the inputs that led to
them. **Replay test** on a note (or `bmo_replay_test`, or `GET
.../notes/{n}/replay.gd`) gives a GDScript file that plays those inputs back
from the start of the game. Save it as `res://bmo/replays/<name>.gd` and
every playtest plays it and files the problem again while it's still there.
Keep it after the fix to catch the bug coming back. **All replay tests
(.zip)** above the list (`GET .../replays.zip`) gives every replay on the run
at once, already in a `bmo/replays/` folder: unzip it into the game.

When a mash sends the player back to where it started in one jump, B.M.O
counts it as a respawn (a death), not a teleport.

## Rounds

`rounds` (1 to 5) mashes that many times, each on a fresh start with a new
random seed, and sums it up: in how many rounds the player died, after how
long (10th percentile, median, 90th), and the median lowest frame rate. When
at least half the rounds die sooner than `BMO_DIE_FAST`, one `too_hard` note
says so. Rounds times seconds can't go over 300.

## Five levels

On the run page, under **Playtest**, or with `bmo_playtest` over MCP.
Levels 1 to 3 restart the game first (`keep_game: true` skips that).

![The playtest card](images/playtest.png)

### 1. Button masher (`basic`)

- Starts the game and screenshots the first screen (a blank screen is noted).
- Presses every visible button with a real mouse click, except Quit and
  Exit. A button nothing is connected to, or one something else covers, is
  noted. So is an error or a frame-rate drop right after the press.
- Mashes random keys (arrows, WASD, Space, Enter, E, Q, ...), the game's own
  input actions and random clicks for `seconds` (default 20). It watches for
  errors, the game closing, the player falling out of the world or getting a
  broken position, health going below zero or over its max, the player dying
  soon (sooner than `BMO_DIE_FAST`), and frame-rate drops. Also:
  - **teleports**: the player jumping more than 400 px (2D) or 8 m (3D)
    between two looks;
  - **going through walls**: a ray between two spots of the player hits a
    solid body (one-way platforms are skipped);
  - **resources**: `ammo`, `coins`, `gold`, `money`, `mana`, `stamina`,
    `lives`, `keys`, `gems`, `score`, `energy` going below zero or over
    their `max_*`;
  - **soft locks**: keys held and the screen not changing at all for 8 s.
- If the game closes, B.M.O notes it with the last error lines and starts it
  again, up to twice.

### 2. To-do list (`todo`)

Your steps, one a line. List dashes, numbers and `[ ]` boxes are fine; `#`
starts a comment. A step that doesn't work becomes a note.

```text
- [ ] click Start
- [ ] hold Right 2
- [ ] press jump
- [ ] see Level 1
- [ ] check Player:health == 100
- [ ] check HUD/Ammo:text == "12"
- [ ] mash 10
- [ ] shot
```

| Step | Does |
| --- | --- |
| `click <button>` | Clicks a button by its text, name or path. Notes it when there's no such button or it doesn't react |
| `click at <x> <y>` | Clicks a spot on the screen |
| `press <key or action>` | Taps a key (`Space`, `Left`, `W`) or an input action (`jump`) |
| `hold <key or action> <seconds>` | Holds it |
| `wait <seconds>` | Waits |
| `type <text>` | Types into whatever has focus |
| `see <text>` | Notes it when no text on screen contains this within a second |
| `check <node>:<property> <op> <value>` | Compares a value; `==`, `!=`, `<`, `<=`, `>`, `>=`. Quoted values are text |
| `mash <seconds>` | Button-mashes for a while (as in level 1) |
| `shot` | Takes a screenshot |

A line B.M.O doesn't know is refused before anything runs, with the line
number.

![The test builder](images/builder.png)

**Build steps by picking.** Above the box, **Look at the game** asks B.M.O
what the running game has: its buttons, input actions and the values it can
check (health, coins, ammo...). Then pick a step (Click a button, Hold a key,
Check a value...), pick what from the list, fill in the value and press
**Add step**. The line lands in the box, so you can still edit it.

**Keep it as a game test.** **Save as game test** turns the list into a
GDScript file for the game's `bmo/tests/` folder (`POST /api/todo.gd`, or
`bmo_todo_to_test` over MCP). Every playtest after that runs it, so a list
you clicked together once keeps checking the game. Screenshot steps are left
out of the file; they only work in a to-do run. Plain-English goals ("beat the first boss") are for an agent
(level 4).

### 3. Advanced checks (`advanced`)

Level 1, plus a preset test (see [Preset tests](#preset-tests)), plus:

- **Animations**: every AnimationPlayer track that moves a node, bone, blend
  shape or property that isn't there (this is what "the hands are broken"
  usually is: an animation still points at an old bone name), method tracks
  calling missing functions, a missing autoplay animation, an AnimationTree
  with no player, AnimatedSprites with no frames or a missing animation, and
  animations that are playing but stuck.
- **Looks**: sprites and texture rects with no picture, meshes with no mesh,
  buttons and labels partly or wholly off the screen, text that doesn't fit
  and is cut off, buttons that overlap.
- **Room to move**: holds left, right, up and down for 0.6 s each from the
  start spot, putting the player back each time. One way much shorter than
  the other is noted as cramped. No movement at all is noted as a control
  problem. Up and down in a side view are skipped unless both move.
- **Health**: nodes with `health`, `hp`, `life` or `hit_points` (and
  `max_health`, `max_hp`, ...) are watched while mashing.
- **Your own playtest scripts**: the game's `bmo/` tests (as in level 1), or
  the script you paste. See below.

B.M.O finds the player in the `player` group, else the first
CharacterBody2D/3D, else a node called Player. Pass `player` when it's
something else.

### 4. An agent plays it

An agent (Hermes, Claude Code) connected to B.M.O's MCP plays the game the
way a first-time player would, runs level 3 first, and files its own notes
with `bmo_note`. Use the **playtest** prompt from B.M.O's MCP server (it
takes `goals`), or copy the message from the dashboard's level 4 button.
B.M.O itself never calls a model here.

### 5. A model plays by sight (`vision`)

A game-playing model (Lumine2) watches the screen and plays with keyboard
and mouse, in lockstep: the game waits while the model looks, then runs
200 ms. B.M.O's checks watch the whole time. Off unless `BMO_VISION_URL` is
set; this is the only level where B.M.O calls a model. See
[vision.md](vision.md).

## Health math and deaths from the game

A game can tell B.M.O what happened by printing a line that starts with
`[bmo] ` and a JSON object. Outside B.M.O it's just a log line, so the game
needs nothing extra:

```gdscript
func _tell(event: Dictionary) -> void:
	print("[bmo] ", JSON.stringify(event))

# when the player takes damage
_tell({"bmo": "damage", "who": "player", "before": before, "amount": dmg, "after": health, "max": max_health})
```

| Event | Fields | B.M.O notes |
| --- | --- | --- |
| `damage`, `heal` | `before`, `amount`, `after`, optional `max`, `min` | `numbers` when `after` isn't `before` -/+ `amount` (kept between `min`, default 0, and `max`) |
| `health` | `value`, optional `max` | `numbers` below zero or over max |
| `spawn` | `who` | remembers the time |
| `death` | `who`, optional `by` | `too_hard` when it's sooner than `BMO_DIE_FAST` (15 s) after the last spawn |
| `buy` | `item`, `cost`, `before`, optional `after` | `numbers` when it cost more than the player had, or `after` isn't `before - cost` |
| `use` | `item`, `changed` | `glitch` when `changed` is false (the item was used up for nothing) |
| `open` | `what`, `needs`, `has` | `glitch` when it opened without what it needs (a door without its key) |
| `goal` | `text` | remembers it; `win` within 5 s clears it, else nothing |
| `win` | | the goal was reached |
| `note` | `kind`, `text`, optional `severity`, `where` | the game's own note, e.g. a "fell through the floor" check |
| `try`, `done`, `fail` | `what` | counts a challenge (below) |

`who` defaults to `player`. The demo game does this, with a health bug on
purpose: every third hit takes 15 but says 10.

## Challenges: did the jump work?

A game can name its hard bits (a jump, a room, a boss) and tell B.M.O each
time a player tries one, makes it or fails it:

```gdscript
Bmo.tried("cross the gap")    # the player reached the edge
Bmo.made_it("cross the gap")  # landed on the other side
Bmo.failed("cross the gap")   # fell in
```

That's `[bmo] {"bmo":"try","what":"cross the gap"}` and so on, so Unity and
Unreal games can print the same lines:

```csharp
Debug.Log("[bmo] {\"bmo\":\"try\",\"what\":\"cross the gap\"}");
```

```cpp
UE_LOG(LogTemp, Display, TEXT("[bmo] {\"bmo\":\"done\",\"what\":\"cross the gap\"}"));
```

At the end of every playtest B.M.O says "cross the gap: made it 2 of 14
tries". After 5 tries or more, a challenge made by fewer than
`BMO_CHALLENGE_PASS` (default 0.3 = 30%) of tries gets a `too_hard` note.
The dashboard shows a table (made it, rate, "too hard" / "works" / "needs
N more tries"); `bmo_feedback` and the notes API (`challenges`,
`pass_rate`) carry the same. Up to 100 challenges a run.

What goes wrong: a game that only says `done` and never `try` still counts
(tries are at least done + fails). A bot that never reaches the challenge
gives "0 tries", not "too hard"; the demo platformer needs a to-do like
`hold Right 3`, since random mashing rarely gets that far.

## Playtest scripts

`res://bmo/playtest.gd` (or a pasted script) runs inside the game:

```gdscript
extends RefCounted

func play(bot) -> void:
	await bot.click("Start")
	await bot.wait(1.0)
	await bot.hold("Right", 2.0)
	var p = bot.player()
	bot.expect(p.global_position.x > 600, "cramped", "couldn't walk past the first wall")
	await bot.press("jump")
	bot.expect(p.health == 100, "numbers", "lost health just by jumping")
	if bot.fps() < 30:
		bot.note("slow", "frame rate under 30 in the first room")
```

`bot` has: `click(name)`, `click_at(x, y)`, `press(key_or_action)`,
`hold(key_or_action, seconds)`, `type_text(text)`, `wait(seconds)`,
`see(text)`, `node(path_or_name)`, `player()`, `fps()`, `secs()`,
`expect(ok, kind, text)`, `note(kind, text, where)` and `tree` (the
SceneTree). A script has about 100 seconds.

## In CI

`scripts/ci-smoke.sh` with `BMO_PLAYTEST=basic` or `advanced` playtests the
game too. It fails on any blocker note, and on major notes that are new since
the last run of the same repo.

## What goes wrong

- **"the game didn't start"**: the main scene or `scene` doesn't load. The
  logs say why.
- **No player found**: put the player node in the `player` group, or pass
  `player`. Without one, the walking test is skipped and deaths are only
  seen through game events or a game-over scene.
- **A button marked "does nothing" that works**: the game reads it some
  other way (polling it from code). Remove the note.
- **Frame-rate notes on CPU runs**: software rendering is slow anyway; a
  drop is only noted when it falls below half of the usual. Check on the GPU
  lane when it matters.
- **Random mashing is not a fair player**: "died after 3 s" from mashing is
  a hint, not a verdict. The note says so.
- **"replay of ...: nothing went wrong"**: the bug is fixed, or the game
  is random enough that the same inputs go another way. Delete the replay.
- The bot's in-game half is `internal/lab/playtest_bot.gd`. After changing
  it, try it on real Godot: start a demo run and run each level (the Go
  tests use a fake runner and can't catch GDScript mistakes).

## Credits

Ideas taken from MIT-licensed playtest projects (ideas only, no code copied):

- **playtest-agent**: the soft-lock, teleport, clip-through and resource
  checks, keeping the inputs with each finding, and "a goal with no win".
- **godot-playtest**: turning a seen bug into a replay test.
- **playtest-lab**: many rounds summed up with percentiles, and notes from
  models staying unverified until checked.
