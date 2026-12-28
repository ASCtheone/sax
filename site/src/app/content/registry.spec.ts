import { Registry, headingIds, tocOf } from './registry';
import { NavGroup, Page } from './types';

const page = (slug: string, extra: Partial<Page> = {}): Page => ({
  slug,
  title: slug.toUpperCase(),
  summary: `about ${slug}`,
  blocks: [],
  ...extra,
});

const groups: NavGroup[] = [
  { title: 'Start', pages: [page('a'), page('b')] },
  {
    title: 'More',
    pages: [
      page('c', {
        blocks: [
          { kind: 'h2', text: 'Port takeover' },
          { kind: 'p', text: 'x' },
          { kind: 'h3', text: 'Details' },
          { kind: 'h2', text: 'Details' },
          { kind: 'h2', text: 'Custom', id: 'mine' },
        ],
      }),
    ],
  },
];

describe('Registry', () => {
  const r = new Registry(groups);

  it('orders pages across groups', () => {
    expect(r.pages.map((p) => p.slug)).toEqual(['a', 'b', 'c']);
    expect(r.first.slug).toBe('a');
  });

  it('finds pages and their group', () => {
    expect(r.find('b')?.title).toBe('B');
    expect(r.find('zzz')).toBeNull();
    expect(r.group('c')).toBe('More');
    expect(r.group('zzz')).toBeNull();
  });

  it('gives neighbours across group boundaries', () => {
    expect(r.neighbours('a')).toEqual({ prev: null, next: groups[0].pages[1] });
    expect(r.neighbours('b').next?.slug).toBe('c');
    expect(r.neighbours('c').next).toBeNull();
    expect(r.neighbours('zzz')).toEqual({ prev: null, next: null });
  });

  it('searches titles, summaries and headings with every word', () => {
    expect(r.search('port takeover').map((h) => h.page.slug)).toEqual(['c']);
    expect(r.search('about').length).toBe(3);
    expect(r.search('about nothing-here')).toEqual([]);
    expect(r.search('   ')).toEqual([]);
    expect(r.search('takeover')[0].group).toBe('More');
  });

  it('refuses a slug used twice', () => {
    expect(() => new Registry([{ title: 'x', pages: [page('a'), page('a')] }])).toThrow(/used twice/);
  });
});

describe('tocOf and headingIds', () => {
  const c = groups[1].pages[0];

  it('lists headings with unique ids', () => {
    expect(tocOf(c)).toEqual([
      { id: 'port-takeover', text: 'Port takeover', level: 2 },
      { id: 'details', text: 'Details', level: 3 },
      { id: 'details-2', text: 'Details', level: 2 },
      { id: 'mine', text: 'Custom', level: 2 },
    ]);
  });

  it('maps block indexes to the same ids', () => {
    expect([...headingIds(c).entries()]).toEqual([
      [0, 'port-takeover'],
      [2, 'details'],
      [3, 'details-2'],
      [4, 'mine'],
    ]);
  });
});
