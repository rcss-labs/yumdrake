import { screen, within } from '@testing-library/react'
import { http, HttpResponse } from 'msw'
import { describe, expect, it } from 'vitest'
import { App } from '../../App'
import { renderApp } from '../../test/render'
import { adminMe, server } from '../../test/server'

describe('the approvals page for a run that changes another AWS account', () => {
  it('says why the run waits for approval', async () => {
    server.use(
      http.get('/api/v1/approvals', () =>
        HttpResponse.json({
          approvals: [
            {
              run_id: 103,
              job_id: 'wipe',
              environment: 'dev-01',
              requested_by_name: 'Yael Barak',
              requested_at: '2026-11-27T11:20:00Z',
              expires_at: '2026-11-27T15:20:00Z',
              versions: [],
              can_approve: true,
              reason: '',
              foreign_reasons: ['needs approval because it changes account 222222222222 (prod-1)'],
            },
          ],
        }),
      ),
    )
    renderApp(<App />, { route: '/approvals', me: adminMe })
    const card = await screen.findByRole('article', { name: /Yael Barak wants to run wipe/ })
    expect(
      within(card).getByText('This run needs approval because it changes account 222222222222 (prod-1).'),
    ).toBeInTheDocument()
  })
})
