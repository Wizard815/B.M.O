# B.M.O agent brief template (level 4)

Send this to the agent (Hermes, Claude Code) after it is connected to
B.M.O's /mcp. Fill in the parts in <angle brackets>.

---

Playtest run <run id> in B.M.O. Call bmo_use_run with run_id <run id>, then
follow B.M.O's "playtest" prompt.

The game: <one line, e.g. "a 2D platformer where you collect coins and avoid goblins">.
Controls: <e.g. arrows to move, Space to jump, X to attack> (bmo_scan lists them).

Goals, in order:
1. <e.g. start a new game from the menu>
2. <e.g. get through the first room>
3. <e.g. buy something in the shop and check the gold went down right>

Look for: <e.g. anything confusing for a first-time player, text that's
hard to read, places you get stuck, deaths that feel unfair>.

File every problem with bmo_note, in plain words, with where it happened.
Finish with bmo_feedback and a three-line summary: what worked, what didn't,
what you'd fix first.
