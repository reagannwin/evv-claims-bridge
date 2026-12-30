import { CommonModule } from '@angular/common';
import { ChangeDetectionStrategy, Component, inject, signal } from '@angular/core';
import { FormsModule } from '@angular/forms';
import { ActivatedRoute, Router, RouterLink } from '@angular/router';

import { ApiService } from '../core/api.service';
import { DenialCategory, Page, WorklistItem, WorklistQuery } from '../core/models';

/**
 * The denial worklist: every claim that did not pay in full, biggest dollars
 * first, with the reason and the next action attached.
 *
 * Filters live in the URL rather than in component state so a biller can send
 * a colleague "here are the authorization denials over $200" as a link.
 */
@Component({
  selector: 'app-worklist',
  standalone: true,
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [CommonModule, FormsModule, RouterLink],
  template: `
    <div class="section-head">
      <div>
        <h1>Denial worklist</h1>
        <p class="muted small">Ordered by denied dollars. Filters are shareable — they live in the URL.</p>
      </div>
      @if (page(); as p) {
        <span class="muted small">{{ p.total }} denied {{ p.total === 1 ? 'claim' : 'claims' }}</span>
      }
    </div>

    <div class="filters">
      <select [ngModel]="filters().category ?? ''" (ngModelChange)="setFilter('category', $event)"
              aria-label="Filter by category">
        <option value="">All categories</option>
        @for (c of categories(); track c.category) {
          <option [value]="c.category">{{ c.label }}</option>
        }
      </select>

      <select [ngModel]="filters().owner ?? ''" (ngModelChange)="setFilter('owner', $event)"
              aria-label="Filter by owner">
        <option value="">Anyone's to fix</option>
        <option value="AGENCY">Agency</option>
        <option value="PAYER">Payer</option>
        <option value="MEMBER">Member</option>
        <option value="NONE">Nobody (write-off)</option>
      </select>

      <select [ngModel]="recoverableValue()" (ngModelChange)="setRecoverable($event)"
              aria-label="Filter by recoverability">
        <option value="">Recoverable or not</option>
        <option value="true">Recoverable only</option>
        <option value="false">Not recoverable</option>
      </select>

      <input type="text" placeholder="Patient or claim id"
             [ngModel]="filters().q ?? ''" (ngModelChange)="setFilter('q', $event)"
             aria-label="Search by patient or claim id" />

      <input type="text" placeholder="Payer"
             [ngModel]="filters().payer ?? ''" (ngModelChange)="setFilter('payer', $event)"
             aria-label="Filter by payer" />

      <input type="number" placeholder="Min $" min="0" style="width:100px"
             [ngModel]="filters().minAmount ?? ''" (ngModelChange)="setFilter('minAmount', $event)"
             aria-label="Minimum denied amount" />

      @if (hasFilters()) {
        <button type="button" class="btn" (click)="clearFilters()">Clear</button>
      }
    </div>

    @if (loading()) {
      <p class="state">Loading…</p>
    } @else if (error()) {
      <p class="state state--error">{{ error() }}</p>
    } @else {
      @if (page(); as p) {
        @if (p.items.length === 0) {
          <p class="state">No denied claims match these filters.</p>
        } @else {
          <div class="card" style="padding:0; overflow:auto">
            <table>
              <thead>
                <tr>
                  <th>Patient</th>
                  <th>Payer</th>
                  <th>Service date</th>
                  <th class="num">Billed</th>
                  <th class="num">Denied</th>
                  <th>Primary reason</th>
                  <th>Visit</th>
                  <th></th>
                </tr>
              </thead>
              <tbody>
                @for (item of p.items; track item.claimId) {
                  <tr>
                    <td>
                      {{ item.patientName }}
                      <div class="muted small">{{ item.submitterId || item.claimFhirId }}</div>
                    </td>
                    <td>{{ item.payerName }}</td>
                    <td>{{ item.serviceDate ? (item.serviceDate | date: 'mediumDate') : '—' }}</td>
                    <td class="num">{{ item.billedAmount | currency: 'USD' }}</td>
                    <td class="num"><strong>{{ item.deniedAmount | currency: 'USD' }}</strong></td>
                    <td>
                      <span class="badge" [class.badge--danger]="!item.recoverable"
                            [class.badge--ok]="item.recoverable">
                        {{ primaryLabel(item) }}
                      </span>
                      @if (item.reasons.length > 1) {
                        <span class="muted small"> +{{ item.reasons.length - 1 }} more</span>
                      }
                    </td>
                    <td>
                      @if (!item.visitLinked) {
                        <span class="badge" title="This claim came from a remittance file, which carries no visit record">
                          Not linked
                        </span>
                      } @else if (item.visitVerified) {
                        <span class="badge badge--ok">Verified</span>
                      } @else {
                        <span class="badge badge--warn" title="No clock-in/clock-out pair on the underlying visit">
                          No times
                        </span>
                      }
                    </td>
                    <td><a [routerLink]="['/worklist', item.claimId]">Open</a></td>
                  </tr>
                }
              </tbody>
            </table>
          </div>

          <div class="pager">
            <button type="button" class="btn" [disabled]="p.offset === 0" (click)="goToPage(-1)">Previous</button>
            <span class="muted small">
              {{ p.offset + 1 }}–{{ lastRowNumber(p) }} of {{ p.total }}
            </span>
            <button type="button" class="btn" [disabled]="p.offset + p.limit >= p.total" (click)="goToPage(1)">
              Next
            </button>
          </div>
        }
      }
    }
  `,
})
export class WorklistComponent {
  private readonly api = inject(ApiService);
  private readonly route = inject(ActivatedRoute);
  private readonly router = inject(Router);

  readonly page = signal<Page<WorklistItem> | null>(null);
  readonly loading = signal(true);
  readonly error = signal('');
  readonly filters = signal<WorklistQuery>({});
  readonly categories = signal<{ category: DenialCategory; label: string }[]>([]);

  constructor() {
    this.api.getDenialCodes().subscribe({
      next: (c) => this.categories.set(c.categories),
      // The catalogue is a convenience for the dropdown; failing to load it
      // must not take the worklist down with it.
      error: () => this.categories.set([]),
    });

    this.route.queryParams.subscribe((params) => {
      const next: WorklistQuery = {
        category: params['category'] || undefined,
        owner: params['owner'] || undefined,
        payer: params['payer'] || undefined,
        q: params['q'] || undefined,
        minAmount: params['minAmount'] ? Number(params['minAmount']) : undefined,
        limit: params['limit'] ? Number(params['limit']) : 25,
        offset: params['offset'] ? Number(params['offset']) : 0,
      };
      if (params['recoverable'] === 'true') {
        next.recoverable = true;
      } else if (params['recoverable'] === 'false') {
        next.recoverable = false;
      }
      this.filters.set(next);
      this.load(next);
    });
  }

  recoverableValue(): string {
    const value = this.filters().recoverable;
    return value === undefined ? '' : String(value);
  }

  hasFilters(): boolean {
    const f = this.filters();
    return Boolean(f.category || f.owner || f.payer || f.q || f.minAmount || f.recoverable !== undefined);
  }

  setFilter(key: keyof WorklistQuery, value: string | number): void {
    // Any filter change resets paging: staying on page 4 of a result set that
    // now has one page shows an empty table and looks like a bug.
    this.navigate({ [key]: value || null, offset: null });
  }

  setRecoverable(value: string): void {
    this.navigate({ recoverable: value || null, offset: null });
  }

  clearFilters(): void {
    this.router.navigate([], { relativeTo: this.route, queryParams: {} });
  }

  goToPage(direction: 1 | -1): void {
    const p = this.page();
    if (!p) {
      return;
    }
    const offset = Math.max(0, p.offset + direction * p.limit);
    this.navigate({ offset: offset === 0 ? null : offset });
  }

  lastRowNumber(p: Page<WorklistItem>): number {
    return Math.min(p.offset + p.limit, p.total);
  }

  /**
   * The category shown in the "Primary reason" column.
   *
   * The API orders reasons by amount, so the first one carries the most money.
   * A claim can be short-paid with no reason codes at all, though, so the
   * lookup has to tolerate an empty array -- which is why this lives here
   * rather than inline in the template, where the compiler reads `reasons[0]`
   * as always defined and flags the guard as redundant (NG8107).
   */
  primaryLabel(item: WorklistItem): string {
    return item.reasons[0]?.categoryLabel ?? 'Other';
  }

  private navigate(params: Record<string, unknown>): void {
    this.router.navigate([], {
      relativeTo: this.route,
      queryParams: params,
      queryParamsHandling: 'merge',
    });
  }

  private load(query: WorklistQuery): void {
    this.loading.set(true);
    this.error.set('');
    this.api.getWorklist(query).subscribe({
      next: (p) => {
        this.page.set(p);
        this.loading.set(false);
      },
      error: () => {
        this.error.set('Could not load the worklist. Is the API running?');
        this.loading.set(false);
      },
    });
  }
}
