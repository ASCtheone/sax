import { TestBed } from '@angular/core/testing';
import { Router, provideRouter, withComponentInputBinding } from '@angular/router';
import { RouterTestingHarness } from '@angular/router/testing';
import { routes } from './app.routes';
import { GUIDE, NAV } from './content/nav';
import { parseInline } from './content/inline';
import { InstallTabs } from './home/install-tabs';
import { INSTALL_METHODS } from './home/install-methods';

describe('routes', () => {
  beforeEach(() => TestBed.configureTestingModule({ providers: [provideRouter(routes, withComponentInputBinding())] }));

  it('renders the home page with install tabs', async () => {
    const h = await RouterTestingHarness.create('/');
    const el = h.routeNativeElement as HTMLElement;
    expect(el.querySelector('h1')?.textContent).toContain('One tool');
    expect(el.querySelectorAll('[role="tab"]').length).toBe(INSTALL_METHODS.length);
  });

  it('redirects /guide to the first page', async () => {
    const h = await RouterTestingHarness.create('/guide');
    expect(TestBed.inject(Router).url).toBe(`/guide/${GUIDE.first.slug}`);
    expect((h.routeNativeElement as HTMLElement).querySelector('h1')?.textContent).toBe(GUIDE.first.title);
  });

  it('renders every guide page with a title, its blocks and the sidebar', async () => {
    const h = await RouterTestingHarness.create();
    for (const p of GUIDE.pages) {
      await h.navigateByUrl(`/guide/${p.slug}`);
      const el = h.routeNativeElement as HTMLElement;
      expect(el.querySelector('article h1')?.textContent, p.slug).toBe(p.title);
      expect(el.querySelectorAll('nav[aria-label="Guide"] a').length).toBe(GUIDE.pages.length);
    }
  });

  it('shows not found for an unknown guide page and an unknown URL', async () => {
    const h = await RouterTestingHarness.create('/guide/nope');
    expect((h.routeNativeElement as HTMLElement).textContent).toContain('There is no guide page called "nope"');
    await h.navigateByUrl('/no/such/page');
    expect((h.routeNativeElement as HTMLElement).textContent).toContain('This page does not exist');
  });
});

describe('content', () => {
  const slugs = new Set(GUIDE.pages.map((p) => p.slug));
  const texts = (): { slug: string; text: string }[] =>
    GUIDE.pages.flatMap((p) =>
      p.blocks.flatMap((b) => {
        const t: string[] = [p.summary];
        if (b.kind === 'p' || b.kind === 'callout') t.push(b.text);
        if (b.kind === 'list') t.push(...b.items);
        if (b.kind === 'table') t.push(...b.head, ...b.rows.flat());
        if (b.kind === 'steps') t.push(...b.items.flatMap((s) => [s.title, s.text ?? '']));
        return t.map((text) => ({ slug: p.slug, text }));
      }),
    );

  it('has every nav group populated and pages with summaries and content', () => {
    for (const g of NAV) {
      expect(g.pages.length, g.title).toBeGreaterThan(0);
    }
    for (const p of GUIDE.pages) {
      expect(p.summary.length, p.slug).toBeGreaterThan(10);
      expect(p.blocks.length, p.slug).toBeGreaterThan(3);
    }
  });

  it('links only to guide pages that exist', () => {
    const broken: string[] = [];
    for (const { slug, text } of texts()) {
      for (const s of parseInline(text)) {
        if (s.kind === 'link' && s.href.startsWith('/guide/')) {
          const target = s.href.slice('/guide/'.length).split('#')[0];
          if (!slugs.has(target)) broken.push(`${slug} -> ${s.href}`);
        }
      }
    }
    expect(broken).toEqual([]);
  });

  it('has no empty code blocks or table rows of the wrong width', () => {
    for (const p of GUIDE.pages) {
      for (const b of p.blocks) {
        if (b.kind === 'code') expect(b.code.trim().length, p.slug).toBeGreaterThan(0);
        if (b.kind === 'table') {
          for (const row of b.rows) expect(row.length, `${p.slug}: ${row[0]}`).toBe(b.head.length);
        }
      }
    }
  });
});

describe('InstallTabs', () => {
  it('switches tabs by click and arrow keys', async () => {
    const f = TestBed.createComponent(InstallTabs);
    await f.whenStable();
    const el = f.nativeElement as HTMLElement;
    const tabs = (): HTMLElement[] => [...el.querySelectorAll<HTMLElement>('[role="tab"]')];
    const selected = (): string | null => el.querySelector('[aria-selected="true"]')?.id ?? null;
    expect(selected()).toBe(`tab-${INSTALL_METHODS[0].id}`);

    tabs()[2].click();
    await f.whenStable();
    expect(selected()).toBe(`tab-${INSTALL_METHODS[2].id}`);
    expect(el.querySelector('[role="tabpanel"]')?.id).toBe(`panel-${INSTALL_METHODS[2].id}`);

    tabs()[2].dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true }));
    await f.whenStable();
    expect(selected()).toBe(`tab-${INSTALL_METHODS[3].id}`);

    tabs()[0].dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowLeft', bubbles: true }));
    await f.whenStable();
    expect(selected()).toBe(`tab-${INSTALL_METHODS[INSTALL_METHODS.length - 1].id}`);
  });
});
