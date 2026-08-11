/**
 * Wire types mirroring the Go API's JSON. Kept hand-written and minimal rather
 * than generated: the surface is small, and a hand-written type is a place to
 * put a comment about what a field actually means.
 */

export type DenialCategory =
  | 'EVV_DATA'
  | 'AUTHORIZATION'
  | 'ELIGIBILITY'
  | 'DUPLICATE'
  | 'TIMELY_FILING'
  | 'CODING'
  | 'PATIENT_RESPONSIBILITY'
  | 'COB'
  | 'CONTRACTUAL'
  | 'MEDICAL_NECESSITY'
  | 'PROVIDER_ENROLLMENT'
  | 'OTHER';

export type DenialOwner = 'AGENCY' | 'PAYER' | 'MEMBER' | 'NONE';

export interface WorklistReason {
  carcCode: string;
  rarcCode?: string;
  description: string;
  category: DenialCategory;
  categoryLabel: string;
  owner: DenialOwner;
  recoverable: boolean;
  suggestedAction: string;
  amount: number;
}

export interface WorklistItem {
  claimId: number;
  claimFhirId: string;
  patientName: string;
  patientFhirId: string;
  payerName: string;
  serviceDate?: string;
  billedAmount: number;
  paidAmount: number;
  deniedAmount: number;
  currency: string;
  outcome: string;
  disposition?: string;
  /** The reason carrying the most money — what a biller should triage on. */
  primaryCategory: DenialCategory;
  primaryOwner: DenialOwner;
  recoverable: boolean;
  /** False when the underlying visit has no clock-in/clock-out pair. */
  visitVerified: boolean;
  /**
   * Whether a visit record exists at all. A claim ingested from an 835
   * remittance has none, so `visitVerified: false` there means "the file never
   * said", not "the caregiver did not clock out". Telling a biller to chase a
   * clock-out that was never in scope wastes their morning.
   */
  visitLinked: boolean;
  /** Which upstream produced the claim: 'fhir' or '835'. */
  claimSource?: string;
  /** The agency's own claim control number, which is what billers search by. */
  submitterId?: string;
  visitFhirId?: string;
  adjudicatedAt?: string;
  reasons: WorklistReason[];
  visitDurationMinutes?: number;
}

export interface Page<T> {
  items: T[];
  total: number;
  limit: number;
  offset: number;
}

export interface CategoryStat {
  category: DenialCategory;
  label: string;
  claimCount: number;
  deniedAmount: number;
  recoverableAmount: number;
}

export interface Stats {
  totalClaims: number;
  deniedClaims: number;
  totalBilled: number;
  totalPaid: number;
  totalDenied: number;
  recoverableDenied: number;
  visitsMissingVerifiedTimes: number;
  byCategory: CategoryStat[];
  generatedAt: string;
}

export interface Visit {
  id: number;
  fhirId: string;
  sourceResource: string;
  status: string;
  serviceType?: string;
  serviceCode?: string;
  scheduledStart?: string;
  scheduledEnd?: string;
  actualStart?: string;
  actualEnd?: string;
  patientName: string;
  practitionerName: string;
  timesVerified: boolean;
  durationMinutes?: number;
}

export interface DenialCode {
  code: string;
  description: string;
  category: DenialCategory;
  owner: DenialOwner;
  recoverable: boolean;
  suggestedAction: string;
}

export interface DenialCatalogue {
  codes: DenialCode[];
  categories: { category: DenialCategory; label: string }[];
}

export interface IngestResult {
  runId: number;
  source: string;
  startedAt: string;
  finishedAt: string;
  durationMillis: number;
  counts: Record<string, number>;
  resourcesFetched: number;
  resourcesUpserted: number;
  skipped?: string[];
}

export interface WorklistQuery {
  category?: string;
  owner?: string;
  recoverable?: boolean;
  payer?: string;
  q?: string;
  minAmount?: number;
  limit?: number;
  offset?: number;
}
