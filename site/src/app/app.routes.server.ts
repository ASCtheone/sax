import { RenderMode, ServerRoute } from '@angular/ssr';
import { GUIDE } from './content/nav';

/** Every page is prerendered to static HTML at build time. */
export const serverRoutes: ServerRoute[] = [
  { path: '', renderMode: RenderMode.Prerender },
  {
    path: 'guide/:slug',
    renderMode: RenderMode.Prerender,
    async getPrerenderParams() {
      return GUIDE.pages.map((p) => ({ slug: p.slug }));
    },
  },
  { path: '**', renderMode: RenderMode.Prerender },
];
