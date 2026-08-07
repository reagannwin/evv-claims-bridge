import { CommonModule } from '@angular/common';
import { ChangeDetectionStrategy, Component, computed, inject, signal } from '@angular/core';
import { RouterLink } from '@angular/router';

import { ApiService } from '../core/api.service';
import { Stats } from '../core/models';

/**
 * The dashboard answers one question: of the money that did not get paid, how
 * much can the agency actually go get, and what is causing it?
 *
 * Total denied on its own is a number to be depressed by. Denied split into
 * recoverable and not is a work queue.
 */
@Component({
  selector: 'app-dashboard',
  standalone: true,
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [CommonModule, RouterLink],
  template: `
    <div class="section-head">
      <div>
        <h1>Denial overview</h1>
        <p class="muted small">
          Synthetic HCBS claims data. No protected health information is present in this system.
        </p>
      </div>
      @if (stats(); as s) {
        <span class="muted small">Generated {{ s.generatedAt | date: 'medium' }}</span>
      }
    </div>

    @if (loading()) {
      <p class="state">Loading…</p>
    } @else if (error()) {
      <p class="state state--error">{{ error() }}</p>
    } @else {
      @if (stats(); as s) {
        <section class="tiles">
          <div class="card">
            <div class="tile__label">Billed</div>
            <div class="tile__value">{{ s.totalBilled | currency: 'USD' }}</div>
            <div class="tile__note">{{ s.totalClaims }} claims adjudicated</div>
          </div>

          <div class="card">
            <div class="tile__label">Paid</div>
            <div class="tile__value">{{ s.totalPaid | currency: 'USD' }}</div>
            <div class="tile__note">{{ collectionRate() }}% of billed</div>
          </div>

          <div class="card">
            <div class="tile__label">Denied</div>
            <div class="tile__value">{{ s.totalDenied | currency: 'USD' }}</div>
            <div class="tile__note">{{ s.deniedClaims }} claims with an adjustment</div>
          </div>

          <div class="card">
            <div class="tile__label">Recoverable</div>
            <div class="tile__value">{{ s.recoverableDenied | currency: 'USD' }}</div>
            <div class="tile__note">
              {{ recoverableShare() }}% of denied dollars have an action someone can take
            </div>
          </div>

          <div class="card">
            <div class="tile__label">Visits missing times</div>
            <div class="tile__value">{{ s.visitsMissingVerifiedTimes }}</div>
            <div class="tile__note">
              No clock-in/clock-out pair — the usual upstream cause of a CARC 16
            </div>
          </div>
        </section>

        <section class="card">
          <h2>Where the denied dollars are</h2>
          @if (s.byCategory.length === 0) {
            <p class="muted">Nothing denied yet. Run an ingest to pull claims.</p>
          } @else {
            <table>
              <thead>
                <tr>
                  <th>Category</th>
                  <th class="num">Claims</th>
                  <th class="num">Denied</th>
                  <th class="num">Recoverable</th>
                  <th>Share of denied</th>
                  <th></th>
                </tr>
              </thead>
              <tbody>
                @for (c of s.byCategory; track c.category) {
                  <tr>
                    <td>{{ c.label }}</td>
                    <td class="num">{{ c.claimCount }}</td>
                    <td class="num">{{ c.deniedAmount | currency: 'USD' }}</td>
                    <td class="num">
                      @if (c.recoverableAmount > 0) {
                        {{ c.recoverableAmount | currency: 'USD' }}
                      } @else {
                        <span class="muted">—</span>
                      }
                    </td>
                    <td style="min-width:140px">
                      <div class="meter" [attr.aria-label]="share(c.deniedAmount) + '% of denied dollars'">
                        <div class="meter__fill" [style.width.%]="share(c.deniedAmount)"></div>
                      </div>
                    </td>
                    <td>
                      <a [routerLink]="['/worklist']" [queryParams]="{ category: c.category }">Work these</a>
                    </td>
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
export class DashboardComponent {
  private readonly api = inject(ApiService);

  readonly stats = signal<Stats | null>(null);
  readonly loading = signal(true);
  readonly error = signal('');

  readonly collectionRate = computed(() => {
    const s = this.stats();
    if (!s || s.totalBilled === 0) {
      return '0';
    }
    return ((s.totalPaid / s.totalBilled) * 100).toFixed(1);
  });

  readonly recoverableShare = computed(() => {
    const s = this.stats();
    if (!s || s.totalDenied === 0) {
      return '0';
    }
    return ((s.recoverableDenied / s.totalDenied) * 100).toFixed(1);
  });

  constructor() {
    this.api.getStats().subscribe({
      next: (s) => {
        this.stats.set(s);
        this.loading.set(false);
      },
      error: () => {
        this.error.set('Could not load the dashboard. Is the API running?');
        this.loading.set(false);
      },
    });
  }

  /** Percentage of total denied dollars a category represents, for the bar. */
  share(amount: number): number {
    const total = this.stats()?.totalDenied ?? 0;
    if (total <= 0) {
      return 0;
    }
    return Math.round((amount / total) * 100);
  }
}
