# Stations: a temporary second B.M.O

Try a branch next to the live B.M.O, then throw it away.

```bash
scripts/station.sh up mouse origin/some-branch
scripts/station.sh list
scripts/station.sh down mouse
```

Each station has its own data folder, login and port (8700 to 8719). It ends
after 24 hours (`STATION_HOURS`). Ended stations are removed the next time you
run `up` or `reap`; nothing removes them on a timer.

`down` removes the container, its image and its settings file. The data folder
moves to `results/`, so you can still read what the tests saw.

What it shares with live: the Workshop key (so the same run limits), the model
keys and the git token. It does not get the fix-list targets. The branch needs
the `BMO_SWEEP` switch, or starting it would close the live B.M.O's runs. A
restart of the live B.M.O still closes a station's runs.

The station runs on the server's Docker, next to `bmo`, and is on the same
network. It has no network filter.
