import { Routes } from '@angular/router';

export const routes: Routes = [
  { path: '', pathMatch: 'full', redirectTo: 'dashboard' },
  {
    path: 'dashboard',
    title: 'Dashboard · EVV Claims Bridge',
    loadComponent: () =>
      import('./dashboard/dashboard.component').then((m) => m.DashboardComponent),
  },
  {
    path: 'worklist',
    title: 'Denial worklist · EVV Claims Bridge',
    loadComponent: () =>
      import('./worklist/worklist.component').then((m) => m.WorklistComponent),
  },
  {
    path: 'worklist/:claimId',
    title: 'Claim detail · EVV Claims Bridge',
    loadComponent: () =>
      import('./worklist/claim-detail.component').then((m) => m.ClaimDetailComponent),
  },
  {
    path: 'visits',
    title: 'Visits · EVV Claims Bridge',
    loadComponent: () => import('./visits/visits.component').then((m) => m.VisitsComponent),
  },
  { path: '**', redirectTo: 'dashboard' },
];
