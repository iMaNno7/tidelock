#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
scratch="$(mktemp -d)"
trap 'rm -rf "$scratch"' EXIT

(cd "$root/go" && go build -o "$scratch/tidelock-go" ./cmd/tidelock)
dotnet build "$root/csharp/src/Tidelock.Cli/Tidelock.Cli.csproj" --configuration Release --output "$scratch/dotnet"

for fixture in "$root"/conformance/cases/*; do
    "$scratch/tidelock-go" run -in "$fixture/input.jsonl" -workers 1 > "$scratch/go-1.txt"
    "$scratch/tidelock-go" run -in "$fixture/input.jsonl" -workers 4 > "$scratch/go-4.txt"
    dotnet "$scratch/dotnet/Tidelock.Cli.dll" run --in "$fixture/input.jsonl" > "$scratch/dotnet.txt"
    cmp "$fixture/expected.txt" "$scratch/go-1.txt"
    cmp "$fixture/expected.txt" "$scratch/go-4.txt"
    cmp "$fixture/expected.txt" "$scratch/dotnet.txt"
done

printf 'All %s shared fixtures matched across Go, .NET, and worker counts.\n' "$(find "$root/conformance/cases" -mindepth 1 -maxdepth 1 -type d | wc -l | tr -d ' ')"
