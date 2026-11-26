#!/usr/bin/env python3
"""Render a dependency-free SVG dot plot from the raw batch benchmark JSON."""

import argparse
import html
import json
import math
from pathlib import Path


ROOT = Path(__file__).resolve().parents[1]
COLORS = {"go": "#167d68", "dotnet": "#6653a6"}


def render(data):
    scenarios = data["scenarios"]
    left, right, top = 285, 850, 108
    row_height = 58
    width, height = 1080, top + row_height * len(scenarios) + 70
    minimum, maximum = 10_000, 1_500_000

    def x(value):
        fraction = (math.log10(value) - math.log10(minimum)) / (math.log10(maximum) - math.log10(minimum))
        return left + fraction * (right - left)

    parts = [
        f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {width} {height}" role="img" aria-labelledby="title desc">',
        '<title id="title">Median batch throughput by implementation</title>',
        f'<desc id="desc">Log-scale comparison of median commands per second for Go and .NET across {len(scenarios)} workloads.</desc>',
        '<rect width="100%" height="100%" fill="#ffffff"/>',
        '<text x="28" y="38" font-family="Arial,sans-serif" font-size="24" font-weight="700" fill="#20242a">Median batch throughput</text>',
        '<text x="28" y="63" font-family="Arial,sans-serif" font-size="13" fill="#626b75">Commands per second, p50; logarithmic horizontal scale</text>',
    ]
    for name, color, x_offset in (("Go", COLORS["go"], 730), (".NET", COLORS["dotnet"], 815)):
        parts.append(f'<circle cx="{x_offset}" cy="82" r="5" fill="{color}"/>')
        parts.append(f'<text x="{x_offset + 11}" y="86" font-family="Arial,sans-serif" font-size="13" fill="#303841">{name}</text>')
    for tick in (10_000, 100_000, 1_000_000):
        xpos = x(tick)
        parts.append(f'<line x1="{xpos:.1f}" y1="{top - 16}" x2="{xpos:.1f}" y2="{height - 45}" stroke="#e3e7eb"/>')
        parts.append(f'<text x="{xpos:.1f}" y="{height - 24}" text-anchor="middle" font-family="Arial,sans-serif" font-size="12" fill="#626b75">{tick:,}</text>')

    for index, scenario in enumerate(scenarios):
        center = top + index * row_height + 13
        label = html.escape(scenario["name"])
        parts.append(f'<text x="28" y="{center + 5}" font-family="Arial,sans-serif" font-size="14" fill="#303841">{label}</text>')
        for offset, implementation in ((-8, "go"), (8, "dotnet")):
            value = scenario["implementations"][implementation]["summary"]["throughput_commands_per_second"]["p50"]
            if value <= 0:
                raise ValueError(f"non-positive throughput for {scenario['name']} / {implementation}")
            xpos = x(value)
            ypos = center + offset
            parts.append(f'<circle cx="{xpos:.1f}" cy="{ypos:.1f}" r="5" fill="{COLORS[implementation]}"/>')
            parts.append(f'<text x="{xpos + 9:.1f}" y="{ypos + 4:.1f}" font-family="Arial,sans-serif" font-size="11" fill="#303841">{value:,.0f}</text>')
        parts.append(f'<line x1="28" y1="{center + 29}" x2="{width - 28}" y2="{center + 29}" stroke="#f0f2f4"/>')

    parts.append(f'<text x="{(left + right) / 2:.1f}" y="{height - 4}" text-anchor="middle" font-family="Arial,sans-serif" font-size="11" fill="#626b75">Higher throughput →</text>')
    parts.append('</svg>')
    return "\n".join(parts) + "\n"


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--input", type=Path, default=ROOT / "benchmarks/results/baseline-local.json")
    parser.add_argument("--output", type=Path, default=ROOT / "benchmarks/results/batch-throughput.svg")
    args = parser.parse_args()
    data = json.loads(args.input.read_text(encoding="utf-8"))
    svg = render(data)
    args.output.parent.mkdir(parents=True, exist_ok=True)
    args.output.write_text(svg, encoding="utf-8")
    print(f"Wrote chart to {args.output}")


if __name__ == "__main__":
    main()
