extends Node2D
## B.M.O demo game. It has a few bugs on purpose, so the playtests have
## something to find: a Shop button wired to nothing, health math that is
## off on every third hit, a wave animation that moves a missing finger,
## a wall that leaves the player almost no room on the left, and a tip
## that runs off the screen.

const SPEED := 320.0
const LEFT_WALL := 430.0 # bug on purpose: the player starts at 460

var score := 0
var health := 100
var max_health := 100
var hits := 0

@onready var player: ColorRect = $Player
@onready var boxes: Node2D = $Boxes
@onready var score_label: Label = $UI/Score
@onready var health_label: Label = $UI/Health


func _ready() -> void:
	$UI/Spawn.pressed.connect(_spawn)
	$UI/Clear.pressed.connect(_clear)
	$UI/Hit.pressed.connect(_hit)
	$Hands/AnimationPlayer.play("wave")
	_tell({"bmo": "spawn", "who": "player"})
	print("BMO demo ready")


func _process(delta: float) -> void:
	var dir := Vector2(
		Input.get_axis("ui_left", "ui_right"),
		Input.get_axis("ui_up", "ui_down")
	)
	if dir != Vector2.ZERO:
		player.position += dir.normalized() * SPEED * delta
		player.position = player.position.clamp(Vector2(LEFT_WALL, 0), Vector2(920, 500))
		score += 1
		score_label.text = "Score: %d" % score
	for box in boxes.get_children():
		box.rotation += delta * 2.0


func _spawn() -> void:
	for i in 500:
		var box := Polygon2D.new()
		box.polygon = PackedVector2Array([Vector2(-6, -6), Vector2(6, -6), Vector2(6, 6), Vector2(-6, 6)])
		box.color = Color.from_hsv(randf(), 0.6, 0.9)
		box.position = Vector2(randf_range(0, 960), randf_range(100, 540))
		boxes.add_child(box)
	print("spawned 500 boxes, total %d" % boxes.get_child_count())


func _clear() -> void:
	for box in boxes.get_children():
		box.queue_free()
	print("cleared boxes")


func _hit() -> void:
	var before := health
	hits += 1
	var damage := 10
	# Bug on purpose: every third hit takes 15, but the game says 10.
	health = max(0, health - (15 if hits % 3 == 0 else damage))
	health_label.text = "Health: %d" % health
	_tell({"bmo": "damage", "who": "player", "before": before, "amount": damage, "after": health, "max": max_health})
	if health == 0:
		_tell({"bmo": "death", "who": "player", "by": "the Take a hit button"})
		health = max_health
		health_label.text = "Health: %d" % health
		_tell({"bmo": "spawn", "who": "player"})


## Tells B.M.O what happened. Outside B.M.O it is just a log line.
func _tell(event: Dictionary) -> void:
	print("[bmo] ", JSON.stringify(event))
