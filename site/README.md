# sax website and guide

The product page and the full guide for sax, as an Angular app. Every route
is prerendered to static HTML (`outputMode: static`), so `dist/site/browser`
can be served by any static host: GitHub Pages, nginx, Caddy, a bucket.

```sh
npm ci
npm start             # dev server on http://localhost:4200
npm test              # unit tests (Vitest): parser, registry, components, every page renders, no broken links
npm run build         # static site in dist/site/browser
```

## Layout

- `src/app/home/`: the landing page and the install tabs (`install-methods.ts`).
- `src/app/guide/`: the guide frame (sidebar, search), the page view (table of contents, previous/next) and the block renderer.
- `src/app/content/`: the content.
  - `types.ts`: the block types a page is made of.
  - `pages/*.ts`: one file per guide page.
  - `nav.ts`: the sidebar groups and their order.
  - `inline.ts`: the inline markup in text fields: `` `code` ``, `**bold**`, `*emphasis*`, `[label](href)`. It renders elements, never HTML.

## Add or change a page

1. Write `src/app/content/pages/<slug>.ts`, exporting a `Page` (copy an existing one).
2. Add it to a group in `nav.ts`.
3. `npm test`: the tests render every page and fail on links to pages that don't exist.

Keep the guide true to the code: CLI details come from the `...Usage` strings in the Go sources, packaging from `packaging/*/README.md`.
