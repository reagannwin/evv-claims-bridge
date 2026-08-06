import { provideHttpClient } from '@angular/common/http';
import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';

import { AppComponent } from './app.component';

describe('AppComponent', () => {
  let fixture: ComponentFixture<AppComponent>;
  let http: HttpTestingController;

  beforeEach(async () => {
    await TestBed.configureTestingModule({
      imports: [AppComponent],
      providers: [provideRouter([]), provideHttpClient(), provideHttpClientTesting()],
    }).compileComponents();

    fixture = TestBed.createComponent(AppComponent);
    http = TestBed.inject(HttpTestingController);
    fixture.detectChanges();
  });

  afterEach(() => http.verify());

  // The synthetic-data badge is a compliance statement, not decoration. If it
  // ever silently disappears, this test is the thing that notices.
  it('always shows the synthetic-data badge', () => {
    const text = (fixture.nativeElement as HTMLElement).textContent ?? '';
    expect(text).toContain('Synthetic data only');
  });

  it('sends an idempotency key when refreshing', () => {
    fixture.componentInstance.refresh();

    const req = http.expectOne('/api/v1/ingest');
    const key = req.request.headers.get('Idempotency-Key');
    expect(key).toBeTruthy();
    expect(key!.length).toBeGreaterThan(8);

    req.flush({ runId: 1, resourcesUpserted: 515, durationMillis: 200 });
    fixture.detectChanges();

    expect(fixture.componentInstance.ingesting()).toBeFalse();
    expect(fixture.componentInstance.ingestMessage()).toContain('515');
  });

  // Double-clicking "Refresh" must not start two full walks of the upstream
  // FHIR server.
  it('ignores a second click while an ingest is running', () => {
    fixture.componentInstance.refresh();
    fixture.componentInstance.refresh();

    const requests = http.match('/api/v1/ingest');
    expect(requests.length).toBe(1);
    requests[0].flush({ runId: 1, resourcesUpserted: 1, durationMillis: 5 });
  });

  it('reports a failed ingest and re-enables the button', () => {
    fixture.componentInstance.refresh();
    http.expectOne('/api/v1/ingest').error(new ProgressEvent('network error'));
    fixture.detectChanges();

    expect(fixture.componentInstance.ingesting()).toBeFalse();
    expect(fixture.componentInstance.ingestMessage()).toContain('Ingest failed');
  });
});
