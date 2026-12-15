using Godot;

// The C# demo's player: arrows move it, Space takes a hit.
// It prints "[bmo] {json}" lines so playtests can check the health math.
public partial class Player : CharacterBody2D
{
    private const float Speed = 240f;
    public int Health = 100;
    public int MaxHealth = 100;

    public override void _Ready()
    {
        GD.Print("[bmo] {\"event\":\"spawn\",\"hp\":" + Health + "}");
    }

    public override void _PhysicsProcess(double delta)
    {
        Velocity = Input.GetVector("ui_left", "ui_right", "ui_up", "ui_down") * Speed;
        MoveAndSlide();
        if (Input.IsActionJustPressed("ui_accept"))
        {
            Hit(10);
        }
    }

    public void Hit(int amount)
    {
        Health -= amount;
        GD.Print("[bmo] {\"event\":\"damage\",\"amount\":" + amount + ",\"hp\":" + Health + "}");
        if (Health <= 0)
        {
            GD.Print("[bmo] {\"event\":\"death\"}");
            Health = MaxHealth;
            Position = new Vector2(480, 270);
        }
    }
}
