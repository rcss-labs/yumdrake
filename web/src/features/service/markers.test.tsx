import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { absentCell, runningCell } from '../../test/handlers'
import { Marker, MarkerWithWords, markersOf } from './markers'

describe('markersOf', () => {
  it('marks a cell that is behind, failed or not deployed by Yumdrake, in a fixed order', () => {
    expect(markersOf(runningCell('1.0.0', { by_yumdrake: false, last_deploy_failed: true, behind: true }))).toEqual(['behind', 'failed', 'outside'])
  })

  it('marks nothing for a healthy cell deployed by Yumdrake', () => {
    expect(markersOf(runningCell('1.0.0'))).toEqual([])
  })

  it('marks nothing for a cell that was not read', () => {
    expect(markersOf(absentCell)).toEqual([])
    expect(markersOf({ ...absentCell, state: 'error', error: 'AccessDenied' })).toEqual([])
  })
})

describe('the marker words', () => {
  it('says the short words for assistive technology inside a cell', () => {
    render(<Marker marker="behind" />)
    expect(screen.getByText('behind')).toBeInTheDocument()
  })

  it('spells out each marker in words where there is room', () => {
    render(
      <>
        <MarkerWithWords marker="behind" />
        <MarkerWithWords marker="failed" />
        <MarkerWithWords marker="outside" />
      </>,
    )
    expect(screen.getByText('Behind another environment with the same label')).toBeInTheDocument()
    expect(screen.getByText('Last deploy failed')).toBeInTheDocument()
    expect(screen.getByText('Not deployed by Yumdrake')).toBeInTheDocument()
  })
})
