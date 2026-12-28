import { Component, type ReactNode } from "react";

interface FaultBoxProps {
  /** There is no other part of the page around the box. */
  alone?: boolean;
  children: ReactNode;
}
/** FaultBox shows a text in place of its content when the program of the page has a fault. */
export class FaultBox extends Component<FaultBoxProps, { fault: string }> {
  state = { fault: "" };
  static getDerivedStateFromError = (e: unknown) => ({ fault: e instanceof Error ? e.message : String(e) });
  render() {
    if (!this.state.fault) return this.props.children;
    const text = (
      <section className="problem">
        <div className="head">
          <h2>This page has a fault</h2>
        </div>
        <div className="block">
          <p>Your tasks continue. Reload the page.</p>
          <p className="sub">{this.state.fault}</p>
          <div className="bar">
            <button type="button" className="main" onClick={() => window.location.reload()}>
              Reload
            </button>
          </div>
        </div>
      </section>
    );
    return this.props.alone ? <main id="page">{text}</main> : text;
  }
}
