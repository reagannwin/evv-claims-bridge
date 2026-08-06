import { provideHttpClient } from '@angular/common/http';
import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { Router, provideRouter } from '@angular/router';

import { WorklistComponent } from './worklist.component';
import { Page, WorklistItem } from '../core/models';

const item: WorklistItem = {
  claimId: 1,
  claimFhirId: 'claim-0001',
  patientName: 'Alvarez, Maria',
  patientFhirId: 'pat-001',
  payerName: 'North Star Health Plan',
  serviceDate: '2026-03-04T00:00:00Z',
  billedAmount: 500,
  paidAmount: 0,
  deniedAmount: 500,
  currency: 'USD',
  outcome: 'error',
  primaryCategory: 'AUTHORIZATION',
  primaryOwner: 'AGENCY',
  recoverable: true,
  visitVerified: false,
  visitFhirId: 'enc-0001',
  reasons: [
    {
      carcCode: '197',
      description: 'Precertification/authorization/notification absent',
      category: 'AUTHORIZATION',
      categoryLabel: 'Authorization',
      owner: 'AGENCY',
      recoverable: true,
      suggestedAction: 'Attach the authorization number and units.',
      amount: 400,
    },
    {
      carcCode: '16',
      description: 'Claim/service lacks information',
      category: 'EVV_DATA',
      categoryLabel: 'Visit data',
      owner: 'AGENCY',
      recoverable: true,
      suggestedAction: 'Check clock-in/clock-out capture.',
      amount: 100,
    },
  ],
};

const page: Page<WorklistItem> = { items: [item], total: 1, limit: 25, offset: 0 };

describe('WorklistComponent', () => {
  let fixture: ComponentFixture<WorklistComponent>;
  let http: HttpTestingController;
  let router: Router;

  beforeEach(async () => {
    await TestBed.configureTestingModule({
      imports: [WorklistComponent],
      providers: [provideRouter([]), provideHttpClient(), provideHttpClientTesting()],
    }).compileComponents();

    fixture = TestBed.createComponent(WorklistComponent);
    http = TestBed.inject(HttpTestingController);
    router = TestBed.inject(Router);
    fixture.detectChanges();
  });

  afterEach(() => http.verify());

  function flushInitialLoad(response: Page<WorklistItem> = page): void {
    http.expectOne('/api/v1/denial-codes').flush({
      codes: [],
      categories: [{ category: 'AUTHORIZATION', label: 'Authorization' }],
    });
    http.expectOne((r) => r.url === '/api/v1/worklist').flush(response);
    fixture.detectChanges();
  }

  it('renders a row per denied claim with the primary reason', () => {
    flushInitialLoad();

    const text = (fixture.nativeElement as HTMLElement).textContent ?? '';
    expect(text).toContain('Alvarez, Maria');
    expect(text).toContain('North Star Health Plan');
    expect(text).toContain('Authorization');
    // Two reasons on one claim: the extra must be summarized, not dropped.
    expect(text).toContain('+1 more');
  });

  it('flags a visit with no clock-out', () => {
    flushInitialLoad();
    const text = (fixture.nativeElement as HTMLElement).textContent ?? '';
    expect(text).toContain('No times');
  });

  it('defaults to a page size of 25', () => {
    http.expectOne('/api/v1/denial-codes').flush({ codes: [], categories: [] });
    const req = http.expectOne((r) => r.url === '/api/v1/worklist');
    expect(req.request.params.get('limit')).toBe('25');
    req.flush(page);
  });

  it('still renders when the denial-code catalogue fails to load', () => {
    http.expectOne('/api/v1/denial-codes').error(new ProgressEvent('network error'));
    http.expectOne((r) => r.url === '/api/v1/worklist').flush(page);
    fixture.detectChanges();

    expect((fixture.nativeElement as HTMLElement).textContent).toContain('Alvarez, Maria');
    expect(fixture.componentInstance.categories()).toEqual([]);
  });

  it('shows an empty state rather than a blank table', () => {
    flushInitialLoad({ items: [], total: 0, limit: 25, offset: 0 });
    expect((fixture.nativeElement as HTMLElement).textContent).toContain('No denied claims match');
  });

  it('surfaces an API failure', () => {
    http.expectOne('/api/v1/denial-codes').flush({ codes: [], categories: [] });
    http.expectOne((r) => r.url === '/api/v1/worklist').error(new ProgressEvent('network error'));
    fixture.detectChanges();

    expect((fixture.nativeElement as HTMLElement).textContent).toContain('Is the API running?');
  });

  it('puts filters in the URL so they can be shared', async () => {
    flushInitialLoad();

    fixture.componentInstance.setFilter('category', 'EVV_DATA');
    await fixture.whenStable();

    expect(router.url).toContain('category=EVV_DATA');
    http.expectOne((r) => r.url === '/api/v1/worklist').flush(page);
  });

  // Changing a filter while on page 3 of the old result set shows an empty
  // table, which reads as "no results" when it is really "wrong offset".
  it('resets paging when a filter changes', async () => {
    flushInitialLoad();

    fixture.componentInstance.setFilter('payer', 'Lakeside');
    await fixture.whenStable();

    expect(router.url).not.toContain('offset=');
    http.expectOne((r) => r.url === '/api/v1/worklist').flush(page);
  });

  it('reports the visible row range', () => {
    flushInitialLoad();
    expect(fixture.componentInstance.lastRowNumber({ items: [], total: 7, limit: 25, offset: 0 })).toBe(7);
    expect(fixture.componentInstance.lastRowNumber({ items: [], total: 70, limit: 25, offset: 25 })).toBe(50);
  });

  it('knows whether any filter is active', () => {
    flushInitialLoad();
    expect(fixture.componentInstance.hasFilters()).toBeFalse();

    fixture.componentInstance.filters.set({ recoverable: false });
    // Explicitly false is an active filter, not an absent one.
    expect(fixture.componentInstance.hasFilters()).toBeTrue();
    expect(fixture.componentInstance.recoverableValue()).toBe('false');
  });
});
