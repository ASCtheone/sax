import { ChangeDetectionStrategy, Component, PLATFORM_ID, inject, input, signal } from '@angular/core';
import { isPlatformBrowser } from '@angular/common';

/** A code block with a label and a copy button. */
@Component({
  selector: 'sax-code',
  changeDetection: ChangeDetectionStrategy.OnPush,
  template: `<figure class="code">
    <figcaption>
      <span class="label">{{ title() || lang() || 'text' }}</span>
      <button type="button" class="copy" (click)="copy()" [attr.aria-label]="'Copy ' + (title() || lang() || 'code')">
        {{ copied() ? 'Copied' : 'Copy' }}
      </button>
    </figcaption>
    <pre tabindex="0"><code>{{ code() }}</code></pre>
  </figure>`,
  styleUrl: './code-block.scss',
})
export class CodeBlock {
  readonly code = input.required<string>();
  readonly lang = input<string | undefined>();
  readonly title = input<string | undefined>();

  protected readonly copied = signal(false);
  private readonly browser = isPlatformBrowser(inject(PLATFORM_ID));
  private timer: ReturnType<typeof setTimeout> | undefined;

  async copy(): Promise<void> {
    if (!this.browser || !navigator.clipboard) {
      return;
    }
    try {
      await navigator.clipboard.writeText(this.code());
      this.copied.set(true);
      clearTimeout(this.timer);
      this.timer = setTimeout(() => this.copied.set(false), 1600);
    } catch {
      // Clipboard refused (permissions, insecure context): leave the label as is.
      this.copied.set(false);
    }
  }
}
