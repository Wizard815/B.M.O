Put extra CA certificates (`*.crt`) here only if your network re-signs TLS,
for example a corporate proxy. They are trusted while the runner image builds
and inside runs. Leave the folder empty otherwise. `*.crt` files are ignored by
git.
