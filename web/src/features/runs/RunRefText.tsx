// Plain text in which "run #N" links to that run's page, for reasons the server writes about other runs.
import { Link } from 'react-router-dom'

export function RunRefText({ text }: { text: string }) {
  const parts = text.split(/(run #\d+)/g)
  return (
    <>
      {parts.map((part, index) => {
        const match = /^run #(\d+)$/.exec(part)
        return match ? (
          <Link key={index} to={`/runs/${match[1]}`}>
            {part}
          </Link>
        ) : (
          part
        )
      })}
    </>
  )
}
