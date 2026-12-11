import { useState, type KeyboardEvent, type Ref } from 'react'
import { Button } from '../../ui'
import { S } from './strings'

export const MAX_MESSAGE_LENGTH = 4000

export interface ComposerProps {
  busy: boolean
  disabled: boolean
  inputRef: Ref<HTMLTextAreaElement>
  onSend(message: string): void
  onStop(): void
}

export function Composer({ busy, disabled, inputRef, onSend, onStop }: ComposerProps) {
  const [text, setText] = useState('')
  const canSend = !disabled && !busy && text.trim() !== ''

  function submit() {
    if (!canSend) return
    onSend(text.trim())
    setText('')
  }

  function onKeyDown(event: KeyboardEvent<HTMLTextAreaElement>) {
    if (event.key === 'Enter' && !event.shiftKey && !event.nativeEvent.isComposing) {
      event.preventDefault()
      submit()
    }
  }

  return (
    <form
      className="assistant-composer"
      onSubmit={(event) => {
        event.preventDefault()
        submit()
      }}
    >
      <textarea
        ref={inputRef}
        aria-label={S.inputLabel}
        value={text}
        maxLength={MAX_MESSAGE_LENGTH}
        rows={2}
        disabled={disabled}
        onChange={(event) => setText(event.target.value)}
        onKeyDown={onKeyDown}
      />
      <div className="assistant-composer-actions">
        {busy && (
          <Button type="button" onClick={onStop}>
            {S.stop}
          </Button>
        )}
        <Button type="submit" variant="primary" disabled={!canSend}>
          {S.send}
        </Button>
      </div>
    </form>
  )
}
