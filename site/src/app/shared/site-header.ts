import { ChangeDetectionStrategy, Component } from '@angular/core';
import { RouterLink, RouterLinkActive } from '@angular/router';

@Component({
  selector: 'sax-header',
  imports: [RouterLink, RouterLinkActive],
  changeDetection: ChangeDetectionStrategy.OnPush,
  template: `<header class="bar">
    <div class="inner">
      <a class="brand" routerLink="/" aria-label="sax home">
        <span class="mark" aria-hidden="true">&gt;_</span>
        <span>sax</span>
      </a>
      <nav aria-label="Main">
        <a routerLink="/guide" routerLinkActive="active">Guide</a>
        <a routerLink="/guide/cli-reference" routerLinkActive="active">CLI</a>
        <a href="/#install">Install</a>
        <a class="gh" href="https://github.com/ASCtheone/sax" target="_blank" rel="noopener noreferrer">GitHub</a>
      </nav>
    </div>
  </header>`,
  styles: `
    .bar {
      position: sticky;
      top: 0;
      z-index: 10;
      height: var(--header-h);
      border-bottom: 1px solid var(--border);
      background: color-mix(in srgb, var(--bg) 85%, transparent);
      backdrop-filter: blur(10px);
    }
    .inner {
      display: flex;
      align-items: center;
      justify-content: space-between;
      height: 100%;
      max-width: var(--wide);
      margin: 0 auto;
      padding: 0 1.5rem;
    }
    .brand {
      display: flex;
      align-items: center;
      gap: 0.55rem;
      font: 700 1.15rem/1 var(--mono);
      color: var(--heading);
      text-decoration: none;
    }
    .mark {
      display: grid;
      place-items: center;
      width: 1.9rem;
      height: 1.9rem;
      border-radius: 7px;
      font-size: 0.8rem;
      color: var(--bg);
      background: var(--accent);
    }
    nav {
      display: flex;
      gap: 0.25rem;
    }
    nav a {
      padding: 0.5rem 0.75rem;
      border-radius: 6px;
      font-size: 0.92rem;
      font-weight: 550;
      color: var(--text-soft);
      text-decoration: none;
    }
    nav a:hover,
    nav a.active {
      color: var(--heading);
      background: var(--surface);
    }
    @media (max-width: 520px) {
      .gh {
        display: none;
      }
    }
  `,
})
export class SiteHeader {}
