import { ChangeDetectionStrategy, Component, inject, signal } from '@angular/core';
import { RouterLink, RouterLinkActive, RouterOutlet } from '@angular/router';

import { ApiService } from './core/api.service';

@Component({
  selector: 'app-root',
  standalone: true,
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [RouterOutlet, RouterLink, RouterLinkActive],
  template: `
    <header class="masthead">
      <div class="masthead__brand">
        <span class="masthead__title">EVV Claims Bridge</span>
        <span class="badge badge--warn" title="No protected health information is present in this system.">
          Synthetic data only
        </span>
      </div>

      <nav class="masthead__nav" aria-label="Main">
        <a routerLink="/dashboard" routerLinkActive="is-active">Dashboard</a>
        <a routerLink="/worklist" routerLinkActive="is-active">Denial worklist</a>
        <a routerLink="/visits" routerLinkActive="is-active">Visits</a>
      </nav>

      <div class="masthead__actions">
        @if (ingestMessage(); as message) {
          <span class="masthead__status" role="status">{{ message }}</span>
        }
        <button type="button" class="btn" (click)="refresh()" [disabled]="ingesting()">
          {{ ingesting() ? 'Refreshing…' : 'Refresh from FHIR' }}
        </button>
      </div>
    </header>

    <main class="page">
      <router-outlet />
    </main>
  `,
  styles: [
    `
      .masthead {
        display: flex;
        flex-wrap: wrap;
        align-items: center;
        gap: 1rem 1.5rem;
        padding: 0.85rem 1.5rem;
        background: var(--surface-strong);
        border-bottom: 1px solid var(--border);
      }
      .masthead__brand {
        display: flex;
        align-items: center;
        gap: 0.6rem;
      }
      .masthead__title {
        font-weight: 650;
        letter-spacing: 0.01em;
      }
      .masthead__nav {
        display: flex;
        gap: 1.25rem;
      }
      .masthead__nav a {
        color: var(--text-muted);
        text-decoration: none;
        padding-bottom: 2px;
        border-bottom: 2px solid transparent;
      }
      .masthead__nav a:hover {
        color: var(--text);
      }
      .masthead__nav a.is-active {
        color: var(--text);
        border-bottom-color: var(--accent);
      }
      .masthead__actions {
        margin-left: auto;
        display: flex;
        align-items: center;
        gap: 0.75rem;
      }
      .masthead__status {
        font-size: 0.85rem;
        color: var(--text-muted);
      }
      .page {
        padding: 1.5rem;
        max-width: 1200px;
        margin: 0 auto;
      }
    `,
  ],
})
export class AppComponent {
  private readonly api = inject(ApiService);

  readonly ingesting = signal(false);
  readonly ingestMessage = signal('');

  /**
   * Pulls fresh data from the upstream FHIR server.
   *
   * The idempotency key is generated once per click, so a retry of the same
   * click replays rather than re-runs, while a genuinely new click starts a new
   * run.
   */
  refresh(): void {
    if (this.ingesting()) {
      return;
    }
    this.ingesting.set(true);
    this.ingestMessage.set('');

    this.api.runIngest(newIdempotencyKey()).subscribe({
      next: (result) => {
        this.ingesting.set(false);
        this.ingestMessage.set(
          `Ingested ${result.resourcesUpserted} resources in ${result.durationMillis} ms — reload a view to see changes.`,
        );
      },
      error: () => {
        this.ingesting.set(false);
        this.ingestMessage.set('Ingest failed. Check the API logs.');
      },
    });
  }
}

function newIdempotencyKey(): string {
  if (typeof crypto !== 'undefined' && 'randomUUID' in crypto) {
    return crypto.randomUUID();
  }
  return `ingest-${Date.now()}-${Math.random().toString(16).slice(2)}`;
}
