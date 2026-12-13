extends RefCounted
## Example game test: B.M.O runs every bmo/tests/*.gd on each playtest.
## Each hit should take exactly 10 health.

func play(bot) -> void:
	var main = bot.node("Main")
	if main == null:
		return # another scene is running (e.g. platformer.tscn)
	for i in 3:
		var before: int = main.health
		await bot.click("Take a hit")
		await bot.wait(0.1)
		bot.expect(main.health == before - 10, "numbers", "hit %d took %d health, not 10" % [i + 1, before - main.health])
