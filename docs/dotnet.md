# C# games (the .NET runner)

Godot games written in C# need the .NET build of Godot and the .NET SDK.
The normal runner has neither, so B.M.O has a second image for them.

## Set it up

```bash
BMO_DOTNET=1 ./scripts/build-runner.sh
```

That builds `bmo-runner:4.7.2-dotnet` inside Workshop's Docker. It holds:

- Godot 4.7.2 .NET (the `mono` download from godotengine.org)
- .NET SDK 8.0.428 and 10.0.404, so games on `net8.0` or `net10.0` build
- the Godot C# packages (`Godot.NET.Sdk`, `GodotSharp`) already downloaded

`BMO_RUNNER_IMAGE_DOTNET` (default `bmo-runner:4.7.2-dotnet`) names it.
Workshop's `WORKSHOP_LIMITS_BMO` already allows `images=bmo-runner:*`.

The image is about 2 GB bigger than the normal one (3.3 GB against 1.4 GB).

## How a C# run works

1. B.M.O clones the game. If it finds a `.csproj`, `.sln` or `.slnx`, or a
   `[dotnet]` section in `project.godot`, the run uses the .NET image. The
   dashboard shows `4.7.2 .NET` as the Godot version.
2. The runner imports the project, then builds the C# code
   (`godot --headless --build-solutions`). The run shows **building C#**.
3. Then everything works as for GDScript games: playtest levels 1 to 5,
   screenshots, the live view, frame rates.

The playtest bot is GDScript, but it can read and call C# code. It reads
health and money in either spelling: `health`, `max_health`, `coins` or
`Health`, `MaxHealth`, `Coins`. In a to-do list, use the C# name:
`check Player:Health == 90`.

Game tests in `bmo/tests/*.gd` stay GDScript. They can call C# methods:
`player.call("Hit", 10)`.

## What goes wrong

- **"this game uses C#, set BMO_RUNNER_IMAGE_DOTNET"**: the .NET image is
  turned off (empty). Build it and set the variable.
- **"this runner has no .NET"**: the run started on the normal image.
  Check `BMO_RUNNER_IMAGE_DOTNET` points at the `-dotnet` image.
- **"the C# build failed"**: the compiler's errors are in the import log
  (run page, Logs). Most often the game needs a NuGet package that isn't in
  the image. Runs have no network, so only the Godot packages are there.
  Fix: add the package to `runner/csharp-warm/BmoWarm.csproj` and rebuild
  the image, so it gets downloaded once at build time.
- **Wrong Godot version**: `Godot.NET.Sdk/4.7.2` in the game's `.csproj`
  should match the image. Another version:
  `BMO_GODOT=4.6.3 BMO_DOTNET=1 ./scripts/build-runner.sh`.
- **A game that needs a newer .NET**: build with
  `--build-arg DOTNET_SDKS="8.0.428 10.0.404 <new>"`.

The demo C# game is `runner/demo-csharp`.
