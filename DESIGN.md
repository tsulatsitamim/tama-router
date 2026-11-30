---
world: utility-meter-panel
seed: seed:b8e208aa0e665766
mode: operate
---

# Design system — tama-router admin

## World

Utility meter panel: pale instrument ground, deep ink, dual meter readings as the signature. Colour only on actionable controls and meaningful state (available / low / exhausted).

## Type

- UI: [IBM Plex Sans](https://fonts.google.com/specimen/IBM+Plex+Sans) 400/500/600
- Data: [IBM Plex Mono](https://fonts.google.com/specimen/IBM+Plex+Mono) tabular
- Scale: 12 / 14 / 16 / 20 / 28 (rem steps, fixed)

## Palette

| Token | Value | Use |
| --- | --- | --- |
| `--ground` | `#E8ECF0` | Page (cool instrument panel) |
| `--surface` | `#F7F9FB` | Panels |
| `--ink` | `#14181D` | Text |
| `--muted` | `#5C6672` | Secondary |
| `--line` | `#C9D1DA` | Rules |
| `--accent` | `#0F6E56` | Primary actions only |
| `--warn` | `#9A6700` | Low remaining |
| `--danger` | `#A32D2D` | Exhausted / delete |
| `--meter-track` | `#D5DCE4` | Meter background |
| `--meter-fill` | `#1F8A6A` | Remaining fill |

## Density

Operate density: tight rows, 1px rules, no nested cards. Shell header + single work column.

## Signature

Each account row shows two meters — **5h** and **7d** — as horizontal fills with tabular remaining %. This is the product’s face.

## Controls

Standard web controls. Soft 6px radius. Focus ring 2px accent. Disabled loses accent fill.

## Motion

150–200ms ease-out on reveal and meter width only.
