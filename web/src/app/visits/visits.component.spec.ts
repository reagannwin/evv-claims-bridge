import { provideHttpClient } from '@angular/common/http';
import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { ComponentFixture, TestBed } from '@angular/core/testing';

import { VisitsComponent } from './visits.component';
import { Page, Visit } from '../core/models';

const encounter: Visit = {
  id: 1,
  fhirId: 'enc-0001',
  sourceResource: 'Encounter',
  status: 'finished',
  serviceType: 'Personal care services',
  serviceCode: 'T1019',
  actualStart: '2026-03-04T09:00:00Z',
  actualEnd: '2026-03-04T11:00:00Z',
  patientName: 'Alvarez, Maria',
  practitionerName: 'Okafor, Ada',
  timesVerified: true,
  durationMinutes: 120,
};

const appointment: Visit = {
  id: 2,
  fhirId: 'appt-0002',
  sourceResource: 'Appointment',
  status: 'booked',
  serviceType: 'Homemaker',
  scheduledStart: '2026-03-05T09:00:00Z',
  scheduledEnd: '2026-03-05T10:00:00Z',
  patientName: 'Vega, Jordan',
  practitionerName: '',
  timesVerified: false,
  durationMinutes: 60,
};

const page: Page<Visit> = { items: [encounter, appointment], total: 2, limit: 100, offset: 0 };

describe('VisitsComponent', () => {
  let fixture: ComponentFixture<VisitsComponent>;
  let http: HttpTestingController;

  beforeEach(async () => {
    await TestBed.configureTestingModule({
      imports: [VisitsComponent],
      providers: [provideHttpClient(), provideHttpClientTesting()],
    }).compileComponents();

    fixture = TestBed.createComponent(VisitsComponent);
    http = TestBed.inject(HttpTestingController);
    fixture.detectChanges();
  });

  afterEach(() => http.verify());

  it('renders verified and unverified visits distinctly', () => {
    http.expectOne((r) => r.url === '/api/v1/visits').flush(page);
    fixture.detectChanges();

    const text = (fixture.nativeElement as HTMLElement).textContent ?? '';
    expect(text).toContain('Verified');
    expect(text).toContain('Unverified');
    expect(text).toContain('Okafor, Ada');
  });

  it('does not send missingTimes until the filter is switched on', () => {
    const first = http.expectOne((r) => r.url === '/api/v1/visits');
    expect(first.request.params.has('missingTimes')).toBeFalse();
    first.flush(page);

    fixture.componentInstance.setMissingOnly(true);
    const second = http.expectOne((r) => r.url === '/api/v1/visits');
    expect(second.request.params.get('missingTimes')).toBe('true');
    second.flush({ items: [appointment], total: 1, limit: 100, offset: 0 });
  });

  // An Appointment has only scheduled times; the table must still show a
  // window rather than two dashes.
  it('falls back to scheduled times when actual times are absent', () => {
    http.expectOne((r) => r.url === '/api/v1/visits').flush(page);
    const component = fixture.componentInstance;

    expect(component.startOf(encounter)).toBe(encounter.actualStart);
    expect(component.startOf(appointment)).toBe(appointment.scheduledStart);
    expect(component.endOf(appointment)).toBe(appointment.scheduledEnd);
  });

  it('shows an empty state', () => {
    http.expectOne((r) => r.url === '/api/v1/visits').flush({ items: [], total: 0, limit: 100, offset: 0 });
    fixture.detectChanges();
    expect((fixture.nativeElement as HTMLElement).textContent).toContain('No visits match');
  });
});
