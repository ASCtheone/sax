import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';
import { RouterLink } from '@angular/router';
import { parseInline } from '../content/inline';

/** Renders guide text with its inline markup as elements, never as HTML. */
@Component({
  selector: 'sax-inline',
  imports: [RouterLink],
  changeDetection: ChangeDetectionStrategy.OnPush,
  template: `@for (s of segments(); track $index) {
    @switch (s.kind) {
      @case ('code') {<code>{{ s.text }}</code>}
      @case ('strong') {<strong>{{ s.text }}</strong>}
      @case ('em') {<em>{{ s.text }}</em>}
      @case ('link') {
        @if (s.kind === 'link' && s.external) {<a [href]="s.href" target="_blank" rel="noopener noreferrer">{{ s.text }}</a>}
        @else if (s.kind === 'link') {<a [routerLink]="s.href">{{ s.text }}</a>}
      }
      @default {{{ s.text }}}
    }
  }`,
})
export class InlineText {
  readonly text = input.required<string>();
  protected readonly segments = computed(() => parseInline(this.text()));
}
