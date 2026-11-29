export type Template = (strings: TemplateStringsArray, ...values: any[]) => any;
export const html: Template;
export function render(vnode: any, parent: any, replaceNode?: any): any;
export function h(type: any, props: any, ...children: any[]): any;
export class Component<P = any, S = any> {
    props: P;
    state: S;
    constructor(props?: P, context?: any);
    setState(state: Partial<S> | ((state: S, props: P) => Partial<S>), callback?: () => void): void;
    forceUpdate(callback?: () => void): void;
    render(props?: P, state?: S, context?: any): any;
}
export function createContext<T = any>(defaultValue: T): any;
export function useState(initialState: any): [any, (value: any) => void];
export function useRef(initialValue: any): { current: any };
export function useReducer(reducer: any, initialState: any): [any, (action: any) => void];
export function useMemo<T>(factory: () => T, inputs: any[]): T;
export function useCallback<T extends (...args: any[]) => any>(callback: T, inputs: any[]): T;
export function useEffect(callback: () => void | (() => void), inputs?: any[]): void;
export function useLayoutEffect(callback: () => void | (() => void), inputs?: any[]): void;
export function useImperativeHandle<T>(ref: any, create: () => T, inputs?: any[]): void;
export function useErrorBoundary(callback?: (error: any, errorInfo: any) => void): [any, () => void];
export function useDebugValue<T>(value: T, formatter?: (value: T) => any): void;
export function useContext<T>(context: any): T;
