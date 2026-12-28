import { slugify } from './inline';
import { NavGroup, Page } from './types';

export interface TocEntry {
  readonly id: string;
  readonly text: string;
  readonly level: 2 | 3;
}

export interface Neighbours {
  readonly prev: Page | null;
  readonly next: Page | null;
}

export interface SearchHit {
  readonly page: Page;
  readonly group: string;
}

/** Pure lookups over the guide's navigation; the app uses one instance. */
export class Registry {
  private readonly ordered: readonly Page[];
  private readonly groupOf: ReadonlyMap<string, string>;

  constructor(readonly groups: readonly NavGroup[]) {
    this.ordered = groups.flatMap((g) => g.pages);
    const seen = new Map<string, string>();
    for (const g of groups) {
      for (const p of g.pages) {
        if (seen.has(p.slug)) {
          throw new Error(`guide: slug "${p.slug}" is used twice`);
        }
        seen.set(p.slug, g.title);
      }
    }
    this.groupOf = seen;
  }

  get pages(): readonly Page[] {
    return this.ordered;
  }

  get first(): Page {
    return this.ordered[0];
  }

  find(slug: string): Page | null {
    return this.ordered.find((p) => p.slug === slug) ?? null;
  }

  group(slug: string): string | null {
    return this.groupOf.get(slug) ?? null;
  }

  neighbours(slug: string): Neighbours {
    const i = this.ordered.findIndex((p) => p.slug === slug);
    if (i < 0) {
      return { prev: null, next: null };
    }
    return { prev: this.ordered[i - 1] ?? null, next: this.ordered[i + 1] ?? null };
  }

  /** Pages whose title, summary or headings contain every word of query. */
  search(query: string): SearchHit[] {
    const words = query.toLowerCase().split(/\s+/).filter(Boolean);
    if (words.length === 0) {
      return [];
    }
    return this.ordered
      .filter((p) => {
        const hay = [p.title, p.summary, ...p.blocks.flatMap((b) => (b.kind === 'h2' || b.kind === 'h3' ? [b.text] : []))]
          .join(' ')
          .toLowerCase();
        return words.every((w) => hay.includes(w));
      })
      .map((page) => ({ page, group: this.groupOf.get(page.slug) ?? '' }));
  }
}

/** A page's headings, with the anchor ids the page renders. */
export function tocOf(page: Page): TocEntry[] {
  return [...headingIds(page)].map(([i, id]) => {
    const b = page.blocks[i] as { kind: 'h2' | 'h3'; text: string };
    return { id, text: b.text, level: b.kind === 'h2' ? 2 : 3 };
  });
}

/** id, or id-2, id-3... when a page repeats a heading. */
function uniqueId(id: string, used: Map<string, number>): string {
  const n = (used.get(id) ?? 0) + 1;
  used.set(id, n);
  return n === 1 ? id : `${id}-${n}`;
}

/** The anchor id of each heading block, by its index in page.blocks. */
export function headingIds(page: Page): ReadonlyMap<number, string> {
  const used = new Map<string, number>();
  const ids = new Map<number, string>();
  page.blocks.forEach((b, i) => {
    if (b.kind === 'h2' || b.kind === 'h3') {
      ids.set(i, uniqueId(b.id ?? slugify(b.text), used));
    }
  });
  return ids;
}
