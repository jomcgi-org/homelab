import { Component, type ReactNode } from "react";

/** Holds a part of the page that loads its own code. A deploy removes the old
 * files, so a page that stayed open can fail to load one. React removes the
 * whole page when nothing catches that error. */
export class LazyBoundary extends Component<
  { fallback: ReactNode; children: ReactNode },
  { failed: boolean }
> {
  state = { failed: false };
  static getDerivedStateFromError() {
    return { failed: true };
  }
  render() {
    return this.state.failed ? this.props.fallback : this.props.children;
  }
}
