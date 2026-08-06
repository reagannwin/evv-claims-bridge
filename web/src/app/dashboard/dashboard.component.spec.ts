import { provideHttpClient } from '@angular/common/http';
import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';

import { DashboardComponent } from './dashboard.component';
import { Stats } from '../core/models';

const stats: Stats = {
  totalClaims: 129,
  deniedClaims: 63,
  totalBilled: 20000,
  totalPaid: 12000,
  totalDenied: 8000,
  recoverableDenied: 5000,
  visitsMissingVerifiedTimes: 59,
  byCategory: [
    { category: 'EVV_DATA', label: 'Visit data', claimCount: 25, deniedAmount: 4000, recoverableAmount: 4000 },
    { category: 'CONTRACTUAL', label: 'Contractual', claimCount: 9, deniedAmount: 2000, recoverableAmount: 0 },
  ],
  generatedAt: '2026-08-06T12:00:00Z',
};

describe('DashboardComponent', () => {
  let fixture: ComponentFixture<DashboardComponent>;
  let http: HttpTestingController;

  beforeEach(async () => {
    await TestBed.configureTestingModule({
      imports: [DashboardComponent],
      providers: [provideRouter([]), provideHttpClient(), provideHttpClientTesting()],
    }).compileComponents();

    fixture = TestBed.createComponent(DashboardComponent);
    http = TestBed.inject(HttpTestingController);
    fixture.detectChanges();
  });

  afterEach(() => http.verify());

  it('renders the category breakdown once stats arrive', () => {
    http.expectOne('/api/v1/stats').flush(stats);
    fixture.detectChanges();

    const text = (fixture.nativeElement as HTMLElement).textContent ?? '';
    expect(text).toContain('Visit data');
    expect(text).toContain('Contractual');
  });

  it('computes collection rate and recoverable share', () => {
    http.expectOne('/api/v1/stats').flush(stats);
    fixture.detectChanges();

    const component = fixture.componentInstance;
    expect(component.collectionRate()).toBe('60.0');
    expect(component.recoverableShare()).toBe('62.5');
  });

  // Dividing by a zero total is the obvious way this screen breaks on an empty
  // database, and an empty database is the first thing anyone sees.
  it('does not divide by zero before any data exists', () => {
    http.expectOne('/api/v1/stats').flush({ ...stats, totalBilled: 0, totalDenied: 0, byCategory: [] });
    fixture.detectChanges();

    const component = fixture.componentInstance;
    expect(component.collectionRate()).toBe('0');
    expect(component.recoverableShare()).toBe('0');
    expect(component.share(100)).toBe(0);
  });

  it('shows an actionable message when the API is unreachable', () => {
    http.expectOne('/api/v1/stats').error(new ProgressEvent('network error'));
    fixture.detectChanges();

    const text = (fixture.nativeElement as HTMLElement).textContent ?? '';
    expect(text).toContain('Is the API running?');
    expect(fixture.componentInstance.loading()).toBeFalse();
  });
});
