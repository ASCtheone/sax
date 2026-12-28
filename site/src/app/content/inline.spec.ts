import { parseInline, slugify } from './inline';

describe('parseInline', () => {
  it('returns plain text as one segment', () => {
    expect(parseInline('hello world')).toEqual([{ kind: 'text', text: 'hello world' }]);
  });

  it('parses code, bold, emphasis and links in order', () => {
    expect(parseInline('run `sax -a w`, **now**, *maybe* see [docs](/guide/x).')).toEqual([
      { kind: 'text', text: 'run ' },
      { kind: 'code', text: 'sax -a w' },
      { kind: 'text', text: ', ' },
      { kind: 'strong', text: 'now' },
      { kind: 'text', text: ', ' },
      { kind: 'em', text: 'maybe' },
      { kind: 'text', text: ' see ' },
      { kind: 'link', text: 'docs', href: '/guide/x', external: false },
      { kind: 'text', text: '.' },
    ]);
  });

  it('keeps markup characters inside code literal', () => {
    expect(parseInline('`*a* [b](c) **d**`')).toEqual([{ kind: 'code', text: '*a* [b](c) **d**' }]);
  });

  it('marks http(s) links external', () => {
    const [seg] = parseInline('[gh](https://github.com/ASCtheone/sax)');
    expect(seg).toEqual({ kind: 'link', text: 'gh', href: 'https://github.com/ASCtheone/sax', external: true });
  });

  it('refuses unsafe link schemes, keeping the label as text', () => {
    expect(parseInline('[x](javascript:alert(1))')).toEqual([{ kind: 'text', text: 'x' }]);
    expect(parseInline('[x](data:text/html,hi)')).toEqual([{ kind: 'text', text: 'x' }]);
  });

  it('leaves unmatched markers as text', () => {
    expect(parseInline('a `b and **c')).toEqual([{ kind: 'text', text: 'a `b and **c' }]);
  });

  it('does not treat a lone star in prose as emphasis', () => {
    expect(parseInline('match *.example.com or 2 * 3')).toEqual([{ kind: 'text', text: 'match *.example.com or 2 * 3' }]);
  });
});

describe('slugify', () => {
  it('makes a stable anchor id', () => {
    expect(slugify('Copy Mode & Scrollback')).toBe('copy-mode-scrollback');
    expect(slugify('`sax cmm up --rollout`')).toBe('sax-cmm-up-rollout');
    expect(slugify('  ')).toBe('section');
  });
});
