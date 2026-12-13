# winget manifests

Templates for loghorn's entry in
[microsoft/winget-pkgs](https://github.com/microsoft/winget-pkgs), as
`JimBeveridge.loghorn`. Each release needs `__VERSION__` (without the `v`)
and `__SHA256__` (the setup.exe's, from the release's `checksums.txt`) filled in.

## Submitting a release by hand

From a Windows machine with [wingetcreate](https://github.com/microsoft/winget-create)
(`winget install wingetcreate`), in Git Bash:

```sh
v=0.3.0
sha=$(curl -fsSL https://github.com/jimbeveridge/loghorn/releases/download/v$v/checksums.txt |
  awk -v f=loghorn-setup-$v.exe '$2 == f {print toupper($1)}')
out=manifests/j/JimBeveridge/loghorn/$v
mkdir -p "$out"
for f in packaging/winget/*.yaml; do
  sed -e "s/__VERSION__/$v/g" -e "s/__SHA256__/$sha/" "$f" > "$out/$(basename "$f")"
done
winget validate --manifest "$out"
wingetcreate submit "$out"
```

`wingetcreate submit` forks winget-pkgs and opens the pull request; Microsoft's
checks install and uninstall the package silently before a moderator merges it.

Once the first version is merged, later ones can come from the release
workflow with `wingetcreate update JimBeveridge.loghorn --version $v --urls
<setup.exe URL> --submit` and a token that can fork and open pull requests.
