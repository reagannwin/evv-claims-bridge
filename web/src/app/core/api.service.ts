import { HttpClient, HttpParams } from '@angular/common/http';
import { Injectable, inject } from '@angular/core';
import { Observable } from 'rxjs';

import {
  DenialCatalogue,
  IngestResult,
  Page,
  Stats,
  Visit,
  WorklistItem,
  WorklistQuery,
} from './models';

/**
 * The single place this app talks to the API.
 *
 * Requests go to relative paths so the same build works behind the dev-server
 * proxy and behind whatever serves the bundle in production — no environment
 * file holding a hard-coded host, which is the usual way a staging build ends
 * up pointed at production.
 */
@Injectable({ providedIn: 'root' })
export class ApiService {
  private readonly http = inject(HttpClient);
  private readonly base = '/api/v1';

  getStats(): Observable<Stats> {
    return this.http.get<Stats>(`${this.base}/stats`);
  }

  getWorklist(query: WorklistQuery = {}): Observable<Page<WorklistItem>> {
    return this.http.get<Page<WorklistItem>>(`${this.base}/worklist`, {
      params: toParams(query),
    });
  }

  getWorklistItem(claimId: number): Observable<WorklistItem> {
    return this.http.get<WorklistItem>(`${this.base}/worklist/${claimId}`);
  }

  getVisits(query: {
    status?: string;
    missingTimes?: boolean;
    q?: string;
    limit?: number;
    offset?: number;
  } = {}): Observable<Page<Visit>> {
    return this.http.get<Page<Visit>>(`${this.base}/visits`, { params: toParams(query) });
  }

  getDenialCodes(): Observable<DenialCatalogue> {
    return this.http.get<DenialCatalogue>(`${this.base}/denial-codes`);
  }

  /**
   * Triggers an ingest.
   *
   * The idempotency key is required rather than optional: this endpoint hits an
   * upstream FHIR server, and a double-click on a "Refresh" button should not
   * cost two full walks of it.
   */
  runIngest(idempotencyKey: string, limit?: number): Observable<IngestResult> {
    return this.http.post<IngestResult>(
      `${this.base}/ingest`,
      limit ? { limit } : {},
      { headers: { 'Idempotency-Key': idempotencyKey } },
    );
  }
}

/**
 * Builds HttpParams, dropping undefined, null and empty-string values so an
 * unset filter never reaches the API as `?payer=`.
 *
 * The parameter is `object` rather than `Record<string, unknown>` deliberately:
 * TypeScript only synthesises an implicit index signature for type aliases, not
 * for interfaces, so passing a `WorklistQuery` to a `Record` parameter fails to
 * compile with "Index signature for type 'string' is missing".
 */
function toParams(query: object): HttpParams {
  let params = new HttpParams();
  for (const [key, value] of Object.entries(query)) {
    if (value === undefined || value === null || value === '') {
      continue;
    }
    params = params.set(key, String(value));
  }
  return params;
}
