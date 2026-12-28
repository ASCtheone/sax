import { ChangeDetectionStrategy, Component } from '@angular/core';
import { RouterLink } from '@angular/router';

@Component({
  selector: 'sax-footer',
  imports: [RouterLink],
  changeDetection: ChangeDetectionStrategy.OnPush,
  template: `<footer>
    <div class="inner">
      <p class="brand">sax</p>
      <nav aria-label="Footer">
        <a routerLink="/guide/installation">Installation</a>
        <a routerLink="/guide/quick-start">Quick start</a>
        <a routerLink="/guide/run-in-production">Production</a>
        <a routerLink="/guide/troubleshooting">Troubleshooting</a>
        <a href="https://github.com/ASCtheone/sax/releases" target="_blank" rel="noopener noreferrer">Releases</a>
        <a href="https://github.com/ASCtheone/sax" target="_blank" rel="noopener noreferrer">Source</a>
      </nav>
      <p class="fine">Open source. Linux, macOS and Windows.</p>
    </div>
  </footer>`,
  styles: `
    footer {
      margin-top: 2rem;
      border-top: 1px solid var(--border);
    }
    .inner {
      display: flex;
      flex-wrap: wrap;
      align-items: center;
      gap: 1rem 2rem;
      max-width: var(--wide);
      margin: 0 auto;
      padding: 2rem 1.5rem 2.5rem;
    }
    .brand {
      margin: 0;
      font: 700 1rem/1 var(--mono);
      color: var(--heading);
    }
    nav {
      display: flex;
      flex-wrap: wrap;
      gap: 0.25rem 1.25rem;
      flex: 1;
    }
    a {
      font-size: 0.9rem;
      color: var(--text-soft);
      text-decoration: none;
    }
    a:hover {
      color: var(--accent);
    }
    .fine {
      margin: 0;
      font-size: 0.85rem;
      color: var(--muted);
    }
  `,
})
export class SiteFooter {}
