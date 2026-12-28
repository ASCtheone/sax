import { ChangeDetectionStrategy, Component, computed, inject, signal } from '@angular/core';
import { NavigationEnd, Router, RouterLink, RouterLinkActive, RouterOutlet } from '@angular/router';
import { takeUntilDestroyed } from '@angular/core/rxjs-interop';
import { filter } from 'rxjs';
import { GUIDE } from '../content/nav';

/** The guide's frame: a sidebar with search, and the page beside it. */
@Component({
  selector: 'sax-guide-layout',
  imports: [RouterOutlet, RouterLink, RouterLinkActive],
  changeDetection: ChangeDetectionStrategy.OnPush,
  templateUrl: './guide-layout.html',
  styleUrl: './guide-layout.scss',
})
export class GuideLayout {
  protected readonly groups = GUIDE.groups;
  protected readonly query = signal('');
  protected readonly hits = computed(() => GUIDE.search(this.query()));
  protected readonly menuOpen = signal(false);

  constructor() {
    // Close the mobile menu and clear the search after every navigation.
    const router = inject(Router);
    router.events
      .pipe(
        filter((e) => e instanceof NavigationEnd),
        takeUntilDestroyed(),
      )
      .subscribe(() => this.reset());
  }

  protected onQuery(event: Event): void {
    this.query.set((event.target as HTMLInputElement).value);
  }

  protected toggleMenu(): void {
    this.menuOpen.update((open) => !open);
  }

  private reset(): void {
    this.menuOpen.set(false);
    this.query.set('');
  }
}
