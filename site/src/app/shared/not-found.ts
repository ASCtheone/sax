import { ChangeDetectionStrategy, Component, inject } from '@angular/core';
import { Title } from '@angular/platform-browser';
import { RouterLink } from '@angular/router';

@Component({
  selector: 'sax-not-found',
  imports: [RouterLink],
  changeDetection: ChangeDetectionStrategy.OnPush,
  template: `<section>
    <p class="code">404</p>
    <h1>This page does not exist</h1>
    <p>The link may be old, or the page may have moved.</p>
    <p><a routerLink="/">Home</a> · <a routerLink="/guide">The guide</a></p>
  </section>`,
  styles: `
    section {
      max-width: 40rem;
      margin: 0 auto;
      padding: 6rem 1.5rem;
      text-align: center;
    }
    .code {
      font: 700 0.9rem/1 var(--mono);
      color: var(--accent);
    }
    h1 {
      color: var(--heading);
    }
  `,
})
export class NotFound {
  constructor() {
    inject(Title).setTitle('Page not found · sax');
  }
}
