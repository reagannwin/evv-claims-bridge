import { provideHttpClient } from '@angular/common/http';
import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { ActivatedRoute, convertToParamMap, provideRouter } from '@angular/router';
import { of } from 'rxjs';

import { ClaimDetailComponent } from './claim-detail.component';
import { WorklistItem } from '../core/models';

const item: WorklistItem = {
  claimId: 7,
  claimFhirId: 'claim-0007',
  patientName: 'Alvarez, Maria',
  patientFhirId: 'pat-001',
  payerName: 'North Star Health Plan',
  billedAmount: 500,
  paidAmount: 0,
  deniedAmount: 500,
  currency: 'USD',
  outcome: 'error',
  primaryCategory: 'AUTHORIZATION',
  primaryOwner: 'AGENCY',
  recoverable: true,
  visitVerified: false,
  visitLinked: true,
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
      rarcCode: 'N290',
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

describe('ClaimDetailComponent', () => {
  let fixture: ComponentFixture<ClaimDetailComponent>;
  let http: HttpTestingController;

  async function open(claimId: string): Promise<HTMLElement> {
    await TestBed.configureTestingModule({
      imports: [ClaimDetailComponent],
      providers: [
        provideRouter([]),
        provideHttpClient(),
        provideHttpClientTesting(),
        {
          provide: ActivatedRoute,
          useValue: { paramMap: of(convertToParamMap({ claimId })) },
        },
      ],
    }).compileComponents();

    fixture = TestBed.createComponent(ClaimDetailComponent);
    http = TestBed.inject(HttpTestingController);
    fixture.detectChanges();
    return fixture.nativeElement as HTMLElement;
  }

  afterEach(() => http.verify());

  // On Angular 18 the page threw "tmp_23_0 is not defined" here and left this
  // table empty, so a biller could not see why a claim was denied.
  it('lists every adjustment reason, with or without a RARC', async () => {
    const page = await open('7');
    http.expectOne('/api/v1/worklist/7').flush(item);
    fixture.detectChanges();

    const rows = Array.from(page.querySelectorAll('tbody tr')).map((r) => r.textContent ?? '');
    expect(rows.length).toBe(2);
    expect(rows[0]).toContain('197');
    expect(rows[0]).toContain('Attach the authorization number and units.');
    expect(rows[0]).not.toContain('RARC');
    expect(rows[1]).toContain('RARC N290');
  });

  it('explains when the claim does not exist', async () => {
    const page = await open('7');
    http.expectOne('/api/v1/worklist/7').flush('', { status: 404, statusText: 'Not Found' });
    fixture.detectChanges();

    expect(page.textContent).toContain('No denied claim with that id.');
  });

  it('rejects an id that is not a number without calling the API', async () => {
    const page = await open('abc');

    expect(page.textContent).toContain('That is not a valid claim id.');
  });
});
