extends Node2D
## B.M.O demo platformer (start it with scene "platformer.tscn"). Bugs on
## purpose, for the playtests to find:
## - the floor is drawn all the way across but has no collision from
##   x 520 to 700, so the player falls through and respawns (dies fast);
## - "Buy boots" sells them for 5 coins when the player has 3;
## - "Open door" opens the locked door without the key.
## It also reports a challenge, "cross the gap" (try / done / fail), so
## B.M.O can say how often players make it.

var coins := 3
var keys := 0
var player: CharacterBody2D
var start := Vector2(120, 380)
var at_gap := false


func _tell(event: Dictionary) -> void:
	print("[bmo] ", JSON.stringify(event))


func _ready() -> void:
	var sky := ColorRect.new()
	sky.color = Color(0.16, 0.2, 0.28)
	sky.size = Vector2(960, 540)
	add_child(sky)
	var ground := ColorRect.new()
	ground.name = "Ground"
	ground.color = Color(0.35, 0.55, 0.3)
	ground.position = Vector2(0, 450)
	ground.size = Vector2(960, 90)
	add_child(ground)
	_floor(0, 520)
	_floor(700, 960)
	_floor(-40, 40, true)
	_floor(920, 1000, true)
	var door := ColorRect.new()
	door.name = "Door"
	door.color = Color(0.5, 0.3, 0.15)
	door.position = Vector2(860, 370)
	door.size = Vector2(40, 80)
	add_child(door)

	player = CharacterBody2D.new()
	player.name = "Player"
	player.set_script(load("res://player.gd"))
	var shape := CollisionShape2D.new()
	var rect := RectangleShape2D.new()
	rect.size = Vector2(24, 32)
	shape.shape = rect
	player.add_child(shape)
	var body := ColorRect.new()
	body.color = Color(0.95, 0.8, 0.35)
	body.position = Vector2(-12, -16)
	body.size = Vector2(24, 32)
	player.add_child(body)
	player.position = start
	player.add_to_group("player")
	add_child(player)
	_tell({"bmo": "spawn", "who": "player"})

	var ui := CanvasLayer.new()
	ui.name = "UI"
	add_child(ui)
	var bar := HBoxContainer.new()
	bar.position = Vector2(10, 10)
	ui.add_child(bar)
	var label := Label.new()
	label.name = "Coins"
	label.text = "Coins: 3"
	bar.add_child(label)
	var buy := Button.new()
	buy.name = "Buy"
	buy.text = "Buy boots (5 coins)"
	buy.pressed.connect(_buy)
	bar.add_child(buy)
	var open := Button.new()
	open.name = "Open"
	open.text = "Open door"
	open.pressed.connect(_open)
	bar.add_child(open)


func _floor(x0: float, x1: float, wall := false) -> void:
	var b := StaticBody2D.new()
	var s := CollisionShape2D.new()
	var r := RectangleShape2D.new()
	if wall:
		r.size = Vector2(x1 - x0, 600)
		b.position = Vector2((x0 + x1) / 2, 150)
	else:
		r.size = Vector2(x1 - x0, 90)
		b.position = Vector2((x0 + x1) / 2, 495)
	s.shape = r
	b.add_child(s)
	add_child(b)


func _buy() -> void:
	var before := coins
	coins -= 5 # bug: no check that the player can pay
	_tell({"bmo": "buy", "item": "boots", "cost": 5, "before": before, "after": coins})
	$UI.get_child(0).get_node("Coins").text = "Coins: %d" % coins


func _open() -> void:
	_tell({"bmo": "open", "what": "the door", "needs": "key", "has": keys > 0})
	$Door.visible = false


func _physics_process(_delta: float) -> void:
	if not at_gap and player.position.x > 480 and player.position.x < 520 and player.is_on_floor():
		at_gap = true
		_tell({"bmo": "try", "what": "cross the gap"})
	elif at_gap and player.position.x < 440:
		at_gap = false  # walked back: gave up on this try
	elif at_gap and player.position.x > 720 and player.is_on_floor():
		at_gap = false
		_tell({"bmo": "done", "what": "cross the gap"})
	if player.position.y > 1400:
		if at_gap:
			at_gap = false
			_tell({"bmo": "fail", "what": "cross the gap"})
		_tell({"bmo": "death", "who": "player", "by": "fell into the gap"})
		player.position = start
		player.velocity = Vector2.ZERO
		_tell({"bmo": "spawn", "who": "player"})
