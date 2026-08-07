import { provideHttpClient } from '@angular/common/http';
import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { TestBed } from '@angular/core/testing';

import { ApiService } from './api.service';
import { Page, Stats, WorklistItem } from './models';

describe('ApiService', () => {
  let service: ApiService;
  let http: HttpTestingController;

  beforeEach(() => {
    TestBed.configureTestingModule({
      providers: [ApiService, provideHttpClient(), provideHttpClientTesting()],
    });
    service = TestBed.inject(ApiService);
    http = TestBed.inject(HttpTestingController);
  });

  afterEach(() => http.verify());

  it('requests stats from the versioned path', () => {
    const stats: Partial<Stats> = { totalClaims: 3, deniedClaims: 2 };
    let received: Stats | undefined;

    service.getStats().subscribe((s) => (received = s));

    const req = http.expectOne('/api/v1/stats');
    expect(req.request.method).toBe('GET');
    req.flush(stats);

    expect(received?.totalClaims).toBe(3);
  });

  it('omits unset filters instead of sending empty parameters', () => {
    service
      .getWorklist({ category: 'EVV_DATA', payer: '', q: undefined, limit: 25 })
      .subscribe();

    const req = http.expectOne((r) => r.url === '/api/v1/worklist');
    expect(req.request.params.get('category')).toBe('EVV_DATA');
    expect(req.request.params.has('payer')).toBeFalse();
    expect(req.request.params.has('q')).toBeFalse();
    expect(req.request.params.get('limit')).toBe('25');
    req.flush({ items: [], total: 0, limit: 25, offset: 0 } satisfies Page<WorklistItem>);
  });

  it('serializes boolean filters', () => {
    service.getWorklist({ recoverable: false }).subscribe();

    const req = http.expectOne((r) => r.url === '/api/v1/worklist');
    // Explicitly false must be sent — it is a real filter, not an unset value.
    expect(req.request.params.get('recoverable')).toBe('false');
    req.flush({ items: [], total: 0, limit: 50, offset: 0 });
  });

  it('sends the idempotency key when triggering an ingest', () => {
    service.runIngest('key-123', 50).subscribe();

    const req = http.expectOne('/api/v1/ingest');
    expect(req.request.method).toBe('POST');
    expect(req.request.headers.get('Idempotency-Key')).toBe('key-123');
    expect(req.request.body).toEqual({ limit: 50 });
    req.flush({ runId: 1 });
  });

  it('posts an empty object when no limit is given', () => {
    service.runIngest('key-456').subscribe();

    const req = http.expectOne('/api/v1/ingest');
    expect(req.request.body).toEqual({});
    req.flush({ runId: 2 });
  });

  it('requests a single worklist item by claim id', () => {
    let received: WorklistItem | undefined;
    service.getWorklistItem(42).subscribe((c) => (received = c));

    // expectOne throws on a mismatch, but jasmine does not count that as an
    // expectation -- without these the spec reports "has no expectations".
    const req = http.expectOne('/api/v1/worklist/42');
    expect(req.request.method).toBe('GET');
    req.flush({ claimId: 42 });

    expect(received?.claimId).toBe(42);
  });

  it('passes visit filters through', () => {
    service.getVisits({ missingTimes: true, status: 'finished' }).subscribe();

    const req = http.expectOne((r) => r.url === '/api/v1/visits');
    expect(req.request.params.get('missingTimes')).toBe('true');
    expect(req.request.params.get('status')).toBe('finished');
    req.flush({ items: [], total: 0, limit: 50, offset: 0 });
  });
});
