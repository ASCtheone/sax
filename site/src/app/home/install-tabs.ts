import { ChangeDetectionStrategy, Component, computed, signal } from '@angular/core';
import { CodeBlock } from '../shared/code-block';
import { InlineText } from '../shared/inline-text';
import { INSTALL_METHODS } from './install-methods';

/** Install instructions as an accessible tab list (arrow keys move between tabs). */
@Component({
  selector: 'sax-install-tabs',
  imports: [CodeBlock, InlineText],
  changeDetection: ChangeDetectionStrategy.OnPush,
  templateUrl: './install-tabs.html',
  styleUrl: './install-tabs.scss',
})
export class InstallTabs {
  protected readonly methods = INSTALL_METHODS;
  protected readonly selected = signal(INSTALL_METHODS[0].id);
  protected readonly current = computed(
    () => this.methods.find((m) => m.id === this.selected()) ?? this.methods[0],
  );

  protected select(id: string): void {
    this.selected.set(id);
  }

  protected onKey(event: KeyboardEvent, index: number): void {
    const step = event.key === 'ArrowRight' ? 1 : event.key === 'ArrowLeft' ? -1 : 0;
    if (step === 0) {
      return;
    }
    event.preventDefault();
    const n = this.methods.length;
    const next = this.methods[(index + step + n) % n];
    this.select(next.id);
    const tab = (event.currentTarget as HTMLElement).parentElement?.querySelector<HTMLElement>(`#tab-${next.id}`);
    tab?.focus();
  }
}
