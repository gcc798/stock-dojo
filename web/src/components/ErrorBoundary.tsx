import { Component, type ErrorInfo, type ReactNode } from "react";

type ErrorBoundaryProps = {
  /** 面板名称，用于展示更明确的错误提示。 */
  label?: string;
  children: ReactNode;
};

type ErrorBoundaryState = {
  error: Error | null;
};

/** 顶层与功能面板级错误边界，防止单个模块异常导致整页白屏。 */
export class ErrorBoundary extends Component<ErrorBoundaryProps, ErrorBoundaryState> {
  override state: ErrorBoundaryState = { error: null };

  static getDerivedStateFromError(error: Error): ErrorBoundaryState {
    return { error };
  }

  override componentDidCatch(error: Error, info: ErrorInfo): void {
    console.error(`[ErrorBoundary:${this.props.label || "App"}]`, error, info.componentStack);
  }

  private readonly handleReset = (): void => {
    this.setState({ error: null });
  };

  override render(): ReactNode {
    if (this.state.error) {
      return (
        <div className="error-boundary-box" role="alert">
          <h3>{this.props.label ? `${this.props.label}加载异常` : "页面渲染异常"}</h3>
          <p>{this.state.error.message || "发生了未知的界面渲染错误"}</p>
          <button type="button" className="radar-btn secondary" onClick={this.handleReset}>
            重试渲染
          </button>
        </div>
      );
    }
    return this.props.children;
  }
}
