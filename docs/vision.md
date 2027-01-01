# Vision playtest: a model plays by sight

Level 5 of the playtests. A game-playing model watches the screen and plays
with keyboard and mouse, the way a person does. It's built for
[Lumine2](https://huggingface.co/LumineResearch/Lumine2) (Apache-2.0, a
Qwen3.5-9B finetune that looks at frames at 5 Hz and answers with 200 ms of
keys and mouse at a time). The other levels read the game's insides; this
one sees what a player sees, so it can get lost, stuck or confused where a
player would.

While it plays, B.M.O's usual checks watch the whole time (deaths, falling
out of the world, walking through walls, soft locks, numbers below zero,
errors, the game's `[bmo]` events). The model's thoughts show in the
playtest's list. A screen that doesn't change for 10 s of play is noted as a
possible soft lock.

![The vision playtest](images/vision.png)

## Lockstep: why a slow model keeps up

Lumine2 expects a new frame every 200 ms. An MI50 through Argos takes a few
seconds a step. So B.M.O plays in lockstep:

1. The game is paused (`SceneTree.paused`) and B.M.O sends the frame.
2. The model answers with one action: mouse movement and six 33 ms slices
   of held keys.
3. The game runs exactly 200 ms of game time (two physics frames a slice at
   60 Hz), with each slice's keys held, then pauses again and sends the next
   frame.

The model sees the same game it would see on a fast card, just slower on
the wall clock. 30 s of play is 150 steps: about 5 to 10 minutes on an MI50.
The game's own code doesn't change; B.M.O adds a `BmoStepper` node under the
root while the playtest runs and takes it away after.

Mouse movement is scaled from a 1920-wide screen to the game's viewport. LB,
RB and MB click where B.M.O's cursor is. The controls the model is told
about come from the game's InputMap ("Jump: Space / W"), so no prompt has to
be written per game.

## A planner beside the game model

A game model presses the buttons well but thinks a fraction of a second
ahead. Name a second, general vision model as `planner` and it looks at the
screen every 5 s of game time and says what to do next ("click Bake, bottom
left"). The game model gets that as the front of its goal. The planner's
instructions show in the playtest's list with 🧭.

`{"level":"vision","model":"lumine2-en-q8","planner":"qwen-small","goal":"...","seconds":60}`

Both models are asked on `BMO_VISION_URL` with `BMO_VISION_KEY`, so the key
must allow both. The game waits while either one thinks.

## Two ways to serve the model

| `BMO_VISION_SERVER` | What | History |
| --- | --- | --- |
| `argos` (default) | Any OpenAI-compatible `/v1`: Argos with the Lumine2 GGUF on llama.cpp. Runs on the MI50 | B.M.O sends the last frames and actions each step, up to `BMO_VISION_HISTORY` (8), then starts over from the newest, so llama.cpp's prompt cache keeps hitting |
| `lumine` | The official Lumine2 server (FP8 SASH engine). Needs an NVIDIA RTX 40/50 or H100; it doesn't run on an MI50 or a P4 | The server keeps 24 s of frames and its thoughts; B.M.O sends one frame a step |

Pick the model per playtest. The dashboard lists `BMO_VISION_MODELS` first,
then every model the server offers, Lumine ones first.

### Lumine2 on Argos (MI50)

Use the GGUF from [AtomicChat/Lumine2-GGUF](https://huggingface.co/AtomicChat/Lumine2-GGUF)
with its `mmproj-Lumine2.gguf`, or
[mradermacher/Lumine2-EN-GGUF](https://huggingface.co/mradermacher/Lumine2-EN-GGUF)
to get thoughts in English.

B.M.O copies the official server on llama.cpp. You do not set these:

- Frames are 1280 pixels wide, the size the model learned from.
- Temperature 1.0 and top-p 0.99. At llama.cpp's defaults the model picks
  "press nothing" again and again.
- Turns with a thought stay in the history. The other frames are a window of
  `BMO_VISION_HISTORY`.
- A thought is forced on the first step, every 6 s of game time, and after
  1 s with nothing pressed.

Both model families: when the picture barely changes for 3 s of game time
(for example the hero walks into a wall), B.M.O drops the recent actions from
the history. The model then looks again. Lumine2 thinks first.

You must set one thing in llama-server:

- **Use a chat template without the `<think>` block.** The template in the
  GGUF puts an empty `<think></think>` before each reply. Lumine2 never saw
  that block, and it then stops playing well. Take the template from
  llama-server's `/props`, remove every mention of `<think>` and `</think>` (the
  `<think>` blocks alone are not enough), and pass the file with
  `--chat-template-file`. Check the result with `/apply-template`.

Two Argos models, so a person can pick speed or quality:

| Argos model | File | Size | For |
| --- | --- | --- | --- |
| `lumine2-q8` | `Lumine2-Q8_0.gguf` | 9.8 GB | best play, fits one 32 GB MI50 with room |
| `lumine2-q4` | `Lumine2-AD-Q4_K_M.gguf` | 6.5 GB | faster steps |

The llama-server line for each (paths as in Argos's models folder):

```sh
llama-server -m /models/Lumine2-Q8_0.gguf --mmproj /models/mmproj-Lumine2.gguf \
  -ngl 99 -c 32768 -fa on -sp --jinja --chat-template-file /models/lumine2.jinja
```

- **`-sp` (`--special`) is required.** Lumine2 answers with special tokens
  (`<|action_start|>`, `<|action_sep|>`, ...). Without `-sp`, llama-server
  drops them and every action is unreadable; B.M.O stops after 20 of them
  and says so.
- `-c 32768` holds 8 frames at 1280 px, 4 thought turns and the reply.

Then point B.M.O at Argos:

```sh
BMO_VISION_URL=http://argos:8080/v1
BMO_VISION_KEY=<an Argos key>          # env only; sent to BMO_VISION_URL only
BMO_VISION_MODELS=lumine2-q8,lumine2-q4
```

Every call carries `X-Argos-Priority: low`, so chat comes first.

### The official server

On a machine with a supported NVIDIA card, run the server from the Lumine2
repo (`server/install.sh`, `server/start.sh`; `--no-reasoning` for instant
mode) and set:

```sh
BMO_VISION_URL=http://<that-machine>:8000/v1
BMO_VISION_SERVER=lumine
```

It has no login, so keep it on a private network or behind a tunnel. It
serves one session: two vision playtests at once get a 409.

## Running one

Dashboard: open a run, **Playtest**, **5 · A model plays by sight**. Pick the
model, how it plays (thinks when it needs to, or actions only), the game
time to play, and what it should try ("get past the first gap and reach the
door").

API: `POST /api/runs/{id}/playtest` with
`{"level":"vision","model":"lumine2-q8","seconds":30,"goal":"...","mode":"adaptive"}`.
MCP: `bmo_playtest` with `level: "vision"`; `bmo_vision_models` lists the
models. It can also start with the run: `"playtest": {"level": "vision"}`.

## Settings

| Variable | Default | What |
| --- | --- | --- |
| `BMO_VISION_URL` | (off) | The model server's `/v1` |
| `BMO_VISION_KEY` | | Bearer key for it |
| `BMO_VISION_SERVER` | `argos` | `argos` or `lumine` (above) |
| `BMO_VISION_MODELS` | | Models offered first; the first is the default |
| `BMO_VISION_WIDTH` | `0` | Frame width sent to the model. 0 is 1280 for Lumine2 and 640 for GameScaling |
| `BMO_VISION_HISTORY` | `8` | Frames of history on an `argos` server |
| `BMO_VISION_MAX_MINUTES` | `30` | Wall-clock limit for one vision playtest |
| `BMO_REPORT_MODEL` | (off) | Chat model for the write-up below (old name `BMO_VISION_REPORT_MODEL` still works); see [plans.md](plans.md) |

## GameScaling: the bigger model

[GameScaling](https://github.com/THUSI-Lab/GameScaling) (Apache-2.0) is a
second family that plays by sight, in 0.8B, 2B, 9B and 27B sizes on
Qwen3.5. A model whose name has `gamescaling` in it gets its prompt and
action format; nothing else to set. It works on the `argos` server only.

GGUF: [mradermacher/GameScaling-27B-S3-GGUF](https://huggingface.co/mradermacher/GameScaling-27B-S3-GGUF),
`Q6_K` (22 GB) with the f16 mmproj fits one 32 GB MI50. Name the Argos model
for example `gamescaling-27b-s3-q6`, with the same llama-server flags as
Lumine2 above, and add it to `BMO_VISION_MODELS`.

It learned from far less gameplay than Lumine2 (1,600 h against 8,788 h),
so bigger may not play better. Tried only with a stand-in server, not yet
with the real model on llama.cpp: check the first run's unreadable count.

## Getting into the game

The players learned gameplay, not loading screens or menus. Two ways in:

- **Start steps** (`start`), one a line: `wait 10`, `click 50 62` (percent
  across and down), `press Enter`. Use them for a known menu.
- **A menu model** (`BMO_MENU_MODEL`, any vision chat model on Argos). Before
  play it looks at the screen and picks wait, one click or one key, until it
  says the game is being played. If nothing happens for 5 s of play it looks
  again, at most 3 times, then the playtest stops as stuck. It can't type, so
  it stops at a password screen.

An exported build has no input map B.M.O can read, so the player is told the
usual PC keys. Give the real ones with `controls` (`Jump: Space`, one a line).

Every playtest model call sends `X-Argos-Loop-Guard: off`: a paused game
sends near-identical requests, and Argos would call that a loop. The step,
time and stuck limits here stop a real one. Other apps keep the guard.

## The write-up

Lumine2 only presses keys. With `BMO_REPORT_MODEL` set (for example
a Gemma or Qwen vision model on Argos), B.M.O asks that model once at the
end: here is the goal, what the player thought and when, the keys it held,
when it died, the challenges and notes so far, and the first, middle and
last frames. It answers with a summary, what worked, and up to 8 notes.

- Notes come in as source `model`, "write-up by <model>", **unverified**
  until you press **I saw it too**. A kind or severity outside the list is
  dropped.
- A server that refuses pictures gets one more try with text only.
- `"no_report": true` in the playtest request skips it.
- It costs one chat call per vision playtest, sent with
  `X-Argos-Priority: low`.
- Levels 1 to 3 get the same write-up ([plans.md](plans.md)).

Tried with Gemma 3 27B: it said the gap is too hard (right) and that the
colors are low-contrast (a matter of taste). Read its notes as a second
opinion, not a verdict.

## What goes wrong

- **"unreadable action" every step**: llama-server without `-sp`, or a model
  that isn't Lumine2. B.M.O runs those steps with nothing pressed.
- **The model server didn't answer**: the first call loads the model in
  Argos and can take a minute. After that, check `BMO_VISION_URL` and the key.
- **Deaths from game events look slow**: the game's `[bmo] spawn` and
  `death` lines are timed on the wall clock, and lockstep stretches it. The
  bot's own death count (in the playtest's numbers) is in game time.
- **Exported builds show deaths as unknown.** B.M.O plays them from
  outside and cannot see a death.
- **3D games with a captured mouse**: B.M.O sends relative mouse motion, so
  mouse look works, but the cursor B.M.O clicks with is its own.
- **It's a 9B model**: it plays well in games like the ones it was trained
  on (third-person 3D, action games) and worse in small 2D prototypes. Treat
  "it got stuck here" as a hint to look, not a verdict.
- **It stands still**: tried on the cloud's CPU with the real Lumine2 Q4
  GGUF on the platformer demo. Every reply was a readable action and the
  lockstep worked, but it pressed nothing (once it pressed F11). Lumine2 is
  trained on 3D PC games; a tiny 2D prototype with a plain picture gives it
  little to go on. Say what to press in the goal, try Q8 on the MI50, and try
  it on a real game. When every step does nothing, B.M.O files a note.
