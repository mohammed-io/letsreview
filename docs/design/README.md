# letsreview design system

The live UI uses a restrained charcoal palette. Blue marks actions and selection; green, amber, and red report review state. The connected stage track on the Projects page encodes the real `layers → security → review` pipeline. Color always appears with a text status.

## Sources of truth

- `internal/server/web/src/index.css`: semantic CSS variables.
- `internal/server/web/tailwind.config.js`: Tailwind aliases, including the shadcn semantic names.
- `internal/server/web/src/ui/kit.tsx`: small shared review components.
- `letsreview-design-system.html`: offline visual reference for foundations and component states.

The semantic variables use space-separated HSL channels, so `bg-background`, `text-foreground`, `bg-card`, `border-border`, `ring-ring`, and the other shadcn-style utilities support opacity modifiers. Keep `--radius` aligned with the Tailwind `sm`, `md`, and `lg` radius aliases. Retain the existing `ink`, `txt`, severity, and diff colors for established review views until each component is deliberately migrated.

## Rules

| Role | Token | Use |
| --- | --- | --- |
| Canvas | `background` | App and page background |
| Surface | `card` | Project and review sections |
| Raised surface | `popover` | Menus and overlays |
| Action | `primary` | One clear action per section, selection, focus |
| Supporting surface | `secondary`, `muted` | Quiet controls and skeletons |
| Risk | `destructive` | Failed passes and destructive confirmation |
| Boundaries | `border`, `input`, `ring` | Dividers, control edges, keyboard focus |

Build page layouts with Tailwind utilities; do not add page-specific CSS classes. Use a 4 px spacing rhythm. Project cards have 24 px padding on desktop and 18 px on narrow screens; major sections have 32–48 px of separation. Use system sans for prose, a slightly tighter display heading, and monospace only for paths, commands, and measured status. Keep loading placeholders close to the final layout, include one plain progress sentence, and disable decorative motion under `prefers-reduced-motion`.

## Lint and checks

The UI lint command runs Oxlint with `@shadcn/lint` through `.oxlintrc.json`:

```sh
cd internal/server/web
npm run lint
npm run typecheck
npm run build
```

When adding a shared component, use the semantic variables and visible focus styles. The lint plugin checks component conventions; visual states still need browser inspection with Chrome DevTools MCP.
