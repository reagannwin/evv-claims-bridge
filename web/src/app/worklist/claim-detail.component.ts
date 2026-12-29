import { CommonModule } from '@angular/common';
import { ChangeDetectionStrategy, Component, inject, signal } from '@angular/core';
import { ActivatedRoute, RouterLink } from '@angular/router';

import { ApiService } from '../core/api.service';
import { WorklistItem } from '../core/models';

/**
 * Drill-down for one denied claim: every reason code, what each one cost, whose
 * problem it is, and the concrete next step.
 */
@Component({
  selector: 'app-claim-detail',
  standalone: true,
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [CommonModule, RouterLink],
  template: `
    <p><a routerLink="/worklist">← Back to worklist</a></p>

    @if (loading()) {
      <p class="state">Loading…</p>
    } @else if (error()) {
      <p class="state state--error">{{ error() }}</p>
    } @else {
      @if (item(); as c) {
        <div class="section-head">
          <div>
            <h1>{{ c.patientName }}</h1>
            <p class="muted small">
              Claim {{ c.claimFhirId }} · {{ c.payerName }}
              @if (c.serviceDate) {
                · service {{ c.serviceDate | date: 'mediumDate' }}
              }
            </p>
          </div>
        </div>

        <section class="tiles">
          <div class="card">
            <div class="tile__label">Billed</div>
            <div class="tile__value">{{ c.billedAmount | currency: 'USD' }}</div>
          </div>
          <div class="card">
            <div class="tile__label">Paid</div>
            <div class="tile__value">{{ c.paidAmount | currency: 'USD' }}</div>
          </div>
          <div class="card">
            <div class="tile__label">Denied</div>
            <div class="tile__value">{{ c.deniedAmount | currency: 'USD' }}</div>
            <div class="tile__note">
              @if (c.recoverable) {
                <span class="badge badge--ok">Has a recoverable line</span>
              } @else {
                <span class="badge badge--danger">Nothing recoverable</span>
              }
            </div>
          </div>
          <div class="card">
            <div class="tile__label">Underlying visit</div>
            <div class="tile__value" style="font-size:1.05rem">
              @if (!c.visitLinked) {
                <span class="badge">Not linked</span>
              } @else if (c.visitVerified) {
                <span class="badge badge--ok">Times verified</span>
              } @else {
                <span class="badge badge--warn">No clock-out</span>
              }
            </div>
            <div class="tile__note">
              @if (!c.visitLinked) {
                No visit record. A remittance file does not contain one.
              } @else {
                {{ c.visitFhirId }}
                @if (c.visitDurationMinutes != null) {
                  · {{ c.visitDurationMinutes }} min
                }
              }
            </div>
          </div>
        </section>

        @if (c.disposition) {
          <p class="muted small">Payer disposition: “{{ c.disposition }}”</p>
        }

        <section class="card">
          <h2>Adjustment reasons</h2>
          @if (c.reasons.length === 0) {
            <p class="muted">
              The payer returned no reason codes — the shortfall is the difference between billed
              and paid. Check the remittance directly.
            </p>
          } @else {
            <table>
              <thead>
                <tr>
                  <th>CARC</th>
                  <th>Reason</th>
                  <th>Category</th>
                  <th>Owner</th>
                  <th class="num">Amount</th>
                </tr>
              </thead>
              <tbody>
                @for (r of c.reasons; track r.carcCode + (r.rarcCode ?? '')) {
                  <tr>
                    <td>
                      <strong>{{ r.carcCode }}</strong>
                      @if (r.rarcCode) {
                        <div class="muted small">RARC {{ r.rarcCode }}</div>
                      }
                    </td>
                    <td>
                      {{ r.description }}
                      <div class="muted small" style="margin-top:.25rem">{{ r.suggestedAction }}</div>
                    </td>
                    <td>
                      <span class="badge" [class.badge--ok]="r.recoverable" [class.badge--danger]="!r.recoverable">
                        {{ r.categoryLabel }}
                      </span>
                    </td>
                    <td>{{ ownerLabel(r.owner) }}</td>
                    <td class="num">{{ r.amount | currency: 'USD' }}</td>
                  </tr>
                }
              </tbody>
            </table>
          }
        </section>
      }
    }
  `,
})
export class ClaimDetailComponent {
  private readonly api = inject(ApiService);
  private readonly route = inject(ActivatedRoute);

  readonly item = signal<WorklistItem | null>(null);
  readonly loading = signal(true);
  readonly error = signal('');

  constructor() {
    this.route.paramMap.subscribe((params) => {
      const raw = params.get('claimId');
      const claimId = Number(raw);
      if (!raw || !Number.isFinite(claimId) || claimId <= 0) {
        this.error.set('That is not a valid claim id.');
        this.loading.set(false);
        return;
      }
      this.loading.set(true);
      this.error.set('');
      this.api.getWorklistItem(claimId).subscribe({
        next: (c) => {
          this.item.set(c);
          this.loading.set(false);
        },
        error: (err: { status?: number }) => {
          this.error.set(
            err?.status === 404
              ? 'No denied claim with that id. It may have been paid on a later remittance.'
              : 'Could not load this claim.',
          );
          this.loading.set(false);
        },
      });
    });
  }

  ownerLabel(owner: string): string {
    switch (owner) {
      case 'AGENCY':
        return 'Agency';
      case 'PAYER':
        return 'Payer';
      case 'MEMBER':
        return 'Member';
      case 'NONE':
        return 'Write-off';
      default:
        return owner;
    }
  }
}
