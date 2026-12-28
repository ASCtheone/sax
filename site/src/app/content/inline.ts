/**
 * A tiny inline-markup parser for guide text: `code`, **bold**, *emphasis*
 * and [label](href). It returns segments that templates render as elements,
 * so content can never inject HTML. Unmatched markers stay literal text.
 */

export type Segment =
  | { readonly kind: 'text' | 'code' | 'strong' | 'em'; readonly text: string }
  | { readonly kind: 'link'; readonly text: string; readonly href: string; readonly external: boolean };

/** Links may point inside the site or to http(s) and mailto, nothing else. */
function safeHref(href: string): { href: string; external: boolean } | null {
  const h = href.trim();
  if (/^(https?:\/\/|mailto:)/i.test(h)) {
    return { href: h, external: true };
  }
  if (h.startsWith('/') || h.startsWith('#') || !h.includes(':')) {
    return { href: h, external: false };
  }
  return null;
}

/** The index of the ")" closing the "(" at open, honouring nested parens. */
function closingParen(s: string, open: number): number {
  let depth = 0;
  for (let i = open; i < s.length; i++) {
    if (s[i] === '(') depth++;
    else if (s[i] === ')' && --depth === 0) return i;
  }
  return -1;
}

interface Match {
  readonly segment: Segment | null; // null: drop the markup, keep nothing
  readonly fallback?: string; // text to emit when segment is null
  readonly end: number; // index after the match
}

function matchAt(s: string, i: number): Match | null {
  const c = s[i];
  if (c === '`') {
    const end = s.indexOf('`', i + 1);
    return end > i + 1 ? { segment: { kind: 'code', text: s.slice(i + 1, end) }, end: end + 1 } : null;
  }
  if (c === '*' && s[i + 1] === '*') {
    const end = s.indexOf('**', i + 2);
    return end > i + 2 ? { segment: { kind: 'strong', text: s.slice(i + 2, end) }, end: end + 2 } : null;
  }
  if (c === '*') {
    const prev = i === 0 ? ' ' : s[i - 1];
    const next = s[i + 1] ?? ' ';
    if (!/[\s(]/.test(prev) || /[\s*.]/.test(next)) return null;
    for (let j = i + 2; j < s.length; j++) {
      if (s[j] === '*' && !/\s/.test(s[j - 1]) && s[j + 1] !== '*') {
        return { segment: { kind: 'em', text: s.slice(i + 1, j) }, end: j + 1 };
      }
    }
    return null;
  }
  if (c === '[') {
    const close = s.indexOf(']', i + 1);
    if (close <= i + 1 || s[close + 1] !== '(') return null;
    const end = closingParen(s, close + 1);
    if (end < 0) return null;
    const label = s.slice(i + 1, close);
    const link = safeHref(s.slice(close + 2, end));
    return link
      ? { segment: { kind: 'link', text: label, ...link }, end: end + 1 }
      : { segment: null, fallback: label, end: end + 1 };
  }
  return null;
}

export function parseInline(text: string): Segment[] {
  const out: Segment[] = [];
  let buf = '';
  const flush = (): void => {
    if (buf) {
      out.push({ kind: 'text', text: buf });
      buf = '';
    }
  };
  let i = 0;
  while (i < text.length) {
    const m = matchAt(text, i);
    if (!m) {
      buf += text[i++];
      continue;
    }
    if (m.segment) {
      flush();
      out.push(m.segment);
    } else {
      buf += m.fallback ?? '';
    }
    i = m.end;
  }
  flush();
  return out;
}

/** A URL-safe anchor id for a heading. */
export function slugify(text: string): string {
  const id = text
    .toLowerCase()
    .replace(/[`*]/g, '')
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '');
  return id || 'section';
}
