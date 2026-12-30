// What stands in for a page that could not be drawn, such as one whose answer
// holds a value it cannot show. The shell around it keeps working.

import { Component, type ReactNode } from 'react'
import { WarningCircle } from '@phosphor-icons/react'
import { Button } from '../ui/button'
import { Empty } from '../ui/notice'

interface Props {
  address: string
  children: ReactNode
}

interface State {
  address: string
  failed: boolean
}

export class PageBoundary extends Component<Props, State> {
  state: State = { address: this.props.address, failed: false }

  static getDerivedStateFromError(): Partial<State> {
    return { failed: true }
  }

  // Another address is another page, which gets its own try.
  static getDerivedStateFromProps({ address }: Props, state: State): State | null {
    return address === state.address ? null : { address, failed: false }
  }

  render() {
    if (!this.state.failed) return this.props.children
    return (
      <div role="alert" className="mt-10">
        <Empty
          icon={<WarningCircle size={26} weight="bold" />}
          title="This page couldn’t be shown"
          body="Fetch got an answer it couldn’t read. Reload the page, or open another one."
          action={<Button onClick={() => location.reload()}>Reload the page</Button>}
        />
      </div>
    )
  }
}
