import { CommonModule } from '@angular/common';
import { ChangeDetectionStrategy, Component, inject, signal } from '@angular/core';
import { FormsModule } from '@angular/forms';

import { ApiService } from '../core/api.service';
import { Page, Visit } from '../core/models';

/**
 * Visit list, with a filter for the population that matters upstream of
 * billing: visits with no clock-in/clock-out pair.
 *
 * A denial is a lagging indicator — by the time CARC 16 comes back, the money
 * is already 30+ days old. The unverified-visit count is the leading one.
 */
@Component({
  selector: 'app-visits',
  standalone: true,
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [CommonModule, FormsModule],
  template: `
    <div class="section-head">
      <div>
        <h1>Visits</h1>
        <p class="muted small">
          Encounters carry delivered times; appointments are scheduled only and never count as verified.
        </p>
      </div>
      @if (page(); as p) {
        <span class="muted small">{{ p.total }} {{ p.total === 1 ? 'visit' : 'visits' }}</span>
      }
    </div>

    <div class="filters">
      <label class="small">
        <input type="checkbox" [ngModel]="missingOnly()" (ngModelChange)="setMissingOnly($event)" />
        Missing verified times only
      </label>

      <input type="text" placeholder="Patient, service, or visit id"
             [ngModel]="search()" (ngModelChange)="setSearch($event)"
             aria-label="Search visits" />
    </div>

    @if (loading()) {
      <p class="state">Loading…</p>
    } @else if (error()) {
      <p class="state state--error">{{ error() }}</p>
    } @else {
      @if (page(); as p) {
        @if (p.items.length === 0) {
          <p class="state">No visits match.</p>
        } @else {
          <div class="card" style="padding:0; overflow:auto">
            <table>
              <thead>
                <tr>
                  <th>Patient</th>
                  <th>Caregiver</th>
                  <th>Service</th>
                  <th>Source</th>
                  <th>Start</th>
                  <th>End</th>
                  <th class="num">Minutes</th>
                  <th>Verification</th>
                </tr>
              </thead>
              <tbody>
                @for (v of p.items; track v.id) {
                  <tr>
                    <td>
                      {{ v.patientName }}
                      <div class="muted small">{{ v.fhirId }}</div>
                    </td>
                    <td>{{ v.practitionerName || '—' }}</td>
                    <td>
                      {{ v.serviceType || '—' }}
                      @if (v.serviceCode) {
                        <div class="muted small">{{ v.serviceCode }}</div>
                      }
                    </td>
                    <td><span class="badge">{{ v.sourceResource }}</span></td>
                    <td>{{ startOf(v) ? (startOf(v) | date: 'short') : '—' }}</td>
                    <td>{{ endOf(v) ? (endOf(v) | date: 'short') : '—' }}</td>
                    <td class="num">{{ v.durationMinutes ?? '—' }}</td>
                    <td>
                      @if (v.timesVerified) {
                        <span class="badge badge--ok">Verified</span>
                      } @else {
                        <span class="badge badge--warn">Unverified</span>
                      }
                    </td>
                  </tr>
                }
              </tbody>
            </table>
          </div>
        }
      }
    }
  `,
})
export class VisitsComponent {
  private readonly api = inject(ApiService);

  readonly page = signal<Page<Visit> | null>(null);
  readonly loading = signal(true);
  readonly error = signal('');
  readonly missingOnly = signal(false);
  readonly search = signal('');

  constructor() {
    this.load();
  }

  setMissingOnly(value: boolean): void {
    this.missingOnly.set(value);
    this.load();
  }

  setSearch(value: string): void {
    this.search.set(value);
    this.load();
  }

  /** An Encounter reports actual times; an Appointment only scheduled ones. */
  startOf(v: Visit): string | undefined {
    return v.actualStart ?? v.scheduledStart;
  }

  endOf(v: Visit): string | undefined {
    return v.actualEnd ?? v.scheduledEnd;
  }

  private load(): void {
    this.loading.set(true);
    this.error.set('');
    this.api
      .getVisits({
        missingTimes: this.missingOnly() ? true : undefined,
        q: this.search() || undefined,
        limit: 100,
      })
      .subscribe({
        next: (p) => {
          this.page.set(p);
          this.loading.set(false);
        },
        error: () => {
          this.error.set('Could not load visits. Is the API running?');
          this.loading.set(false);
        },
      });
  }
}
