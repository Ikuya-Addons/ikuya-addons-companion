# tools/sync-extension.ps1 -- copies the scripts that run inside Spotify into
# the Go packages that embed them. The files under spicetify/ are the source;
# run this after editing one. Writes LF line endings so the copies compare byte
# for byte.

$ErrorActionPreference = "Stop"

$repoRoot = Split-Path -Parent $PSScriptRoot
$copies = @(
    @("spicetify\wowify.js", "internal\spicetify\extension\wowify.js"),
    @("spicetify\wowify-direct.js", "internal\spotifydirect\assets\wowify-direct.js")
)

foreach ($copy in $copies) {
    $source = Join-Path $repoRoot $copy[0]
    $target = Join-Path $repoRoot $copy[1]
    $text = [System.IO.File]::ReadAllText($source).Replace("`r`n", "`n")
    [System.IO.File]::WriteAllText($target, $text, (New-Object System.Text.UTF8Encoding($false)))
    Write-Host ("synced " + $copy[0].Replace("\", "/") + " -> " + $copy[1].Replace("\", "/"))
}
