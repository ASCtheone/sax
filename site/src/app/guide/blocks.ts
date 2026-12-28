import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';
import { headingIds } from '../content/registry';
import { Page } from '../content/types';
import { CodeBlock } from '../shared/code-block';
import { InlineText } from '../shared/inline-text';

/** Renders a page's blocks. */
@Component({
  selector: 'sax-blocks',
  imports: [CodeBlock, InlineText],
  changeDetection: ChangeDetectionStrategy.OnPush,
  templateUrl: './blocks.html',
  styleUrl: './blocks.scss',
})
export class Blocks {
  readonly page = input.required<Page>();
  protected readonly ids = computed(() => headingIds(this.page()));
}
