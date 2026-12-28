import { ChangeDetectionStrategy, Component, computed, effect, inject, input } from '@angular/core';
import { Meta, Title } from '@angular/platform-browser';
import { RouterLink } from '@angular/router';
import { GUIDE } from '../content/nav';
import { tocOf } from '../content/registry';
import { InlineText } from '../shared/inline-text';
import { Blocks } from './blocks';

/** One guide page, chosen by the :slug route parameter. */
@Component({
  selector: 'sax-guide-page',
  imports: [Blocks, InlineText, RouterLink],
  changeDetection: ChangeDetectionStrategy.OnPush,
  templateUrl: './guide-page.html',
  styleUrl: './guide-page.scss',
})
export class GuidePage {
  /** Bound from the route (withComponentInputBinding). */
  readonly slug = input<string>('');

  protected readonly page = computed(() => GUIDE.find(this.slug()));
  protected readonly group = computed(() => GUIDE.group(this.slug()));
  protected readonly toc = computed(() => {
    const p = this.page();
    return p ? tocOf(p).filter((e) => e.level === 2) : [];
  });
  protected readonly around = computed(() => GUIDE.neighbours(this.slug()));

  constructor() {
    const title = inject(Title);
    const meta = inject(Meta);
    effect(() => {
      const p = this.page();
      title.setTitle(p ? `${p.title} · sax guide` : 'Page not found · sax guide');
      meta.updateTag({ name: 'description', content: p?.summary ?? 'This guide page does not exist.' });
    });
  }
}
