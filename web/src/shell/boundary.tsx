// A screen that could not be drawn: most often its code could not be
// loaded because the hub stopped answering (an upgrade, a restart, a lost
// network). The shell stays, with what happened and a way to try again;
// another address starts afresh, without drawing the screens anew.

import { Component, type ReactNode } from "react";

interface Props {
  /** The address shown: a failure holds only on the address it happened on. */
  at: string;
  children: ReactNode;
}

interface State {
  failedAt: string | null;
}

/** The failure of the address shown now, before componentDidCatch names it. */
const HERE = "\u0000here";

export class ScreenBoundary extends Component<Props, State> {
  override state: State = { failedAt: null };

  // The address is not known here; componentDidCatch names it.
  static getDerivedStateFromError(): State {
    return { failedAt: HERE };
  }

  static getDerivedStateFromProps(props: Props, state: State): State | null {
    return state.failedAt !== null && state.failedAt !== HERE && state.failedAt !== props.at ? { failedAt: null } : null;
  }

  override componentDidCatch() {
    this.setState({ failedAt: this.props.at });
  }

  override render() {
    if (this.state.failedAt === null) {
      return this.props.children;
    }
    return (
      <section className="panel" role="alert">
        <p className="note">
          This screen could not be loaded: the hub did not answer, or it was updated meanwhile.{" "}
          <button type="button" className="btn" onClick={() => window.location.reload()}>
            Load it again
          </button>
        </p>
      </section>
    );
  }
}
