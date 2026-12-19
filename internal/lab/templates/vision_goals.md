# B.M.O vision goal template (level 5)

The goal is the one thing Lumine2 is told besides the controls (B.M.O reads
those from the game's input map). Keep it short, concrete and visible on
screen. It's a player, not a tester: B.M.O's checks find the bugs while it
plays.

Good goals (one target it can see):
- Walk right, jump over the gap and reach the brown door.
- Start a new game from the menu, then walk to the first enemy and attack it.
- Open the shop and buy the cheapest item.
- Explore the first room and pick up every coin you see.
- Find the exit of the cave.

Weak goals (too vague or about things it can't see):
- Test the game.            (it doesn't know what testing is)
- Check the health math.    (that's level 2 or 3, or a [bmo] event)
- Beat the whole game.      (too long; pick one room or one fight)

Tips:
- Say which keys matter if the game is unusual: "use X to attack".
- 20 to 60 s of game time is plenty for one goal.
- Have the game call Bmo.win() (bmo_events.gd) when the goal is reached.
  The playtest stops there and says after how many seconds, so you can
  compare runs: "reached the door in 14 s" is a number you can track.
