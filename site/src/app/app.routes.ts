import { Routes } from '@angular/router';
import { GUIDE } from './content/nav';
import { GuideLayout } from './guide/guide-layout';
import { GuidePage } from './guide/guide-page';
import { Home } from './home/home';
import { NotFound } from './shared/not-found';

export const routes: Routes = [
  { path: '', component: Home, pathMatch: 'full' },
  {
    path: 'guide',
    component: GuideLayout,
    children: [
      { path: '', pathMatch: 'full', redirectTo: GUIDE.first.slug },
      { path: ':slug', component: GuidePage },
    ],
  },
  { path: '**', component: NotFound },
];
