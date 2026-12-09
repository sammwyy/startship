import {
  useEffect,
  useCallback,
  useLayoutEffect,
  useRef,
  useState,
  type PointerEvent,
} from "react";

const MIN_ZOOM = 0.25;
const MAX_ZOOM = 2;
const ZOOM_STEP = 1.25;
const clamp = (zoom: number) => Math.min(MAX_ZOOM, Math.max(MIN_ZOOM, zoom));
type Point = { x: number; y: number };
type Camera = { zoom: number; point?: Point; anchor?: Point };

export function useMapViewport(vertical: boolean, enabled: boolean) {
  const viewport = useRef<HTMLDivElement>(null);
  const sheet = useRef<HTMLDivElement>(null);
  const board = useRef<HTMLDivElement>(null);
  const [camera, setCamera] = useState<Camera>({ zoom: 1 });
  const [size, setSize] = useState({ width: 0, height: 0 });
  const [dragging, setDragging] = useState(false);
  const drag = useRef<
    (Point & { scrollX: number; scrollY: number; id: number }) | null
  >(null);
  const initialized = useRef(false);

  useLayoutEffect(() => {
    const element = board.current;
    const frame = viewport.current;
    if (!element || !frame || vertical) {
      initialized.current = false;
      return;
    }
    const measure = () => {
      const width = element.offsetWidth;
      const height = element.offsetHeight;
      setSize((old) =>
        old.width === width && old.height === height ? old : { width, height },
      );
      if (!initialized.current && width && frame.clientWidth) {
        initialized.current = true;
        setCamera({ zoom: clamp(Math.min(1, frame.clientWidth / width)) });
      }
    };
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    return () => observer.disconnect();
  }, [vertical, enabled]);

  useLayoutEffect(() => {
    const frame = viewport.current;
    const surface = sheet.current;
    if (!frame || !surface || vertical) return;
    const { point, anchor, zoom } = camera;
    if (!point || !anchor) return;
    frame.scrollLeft = surface.offsetLeft + point.x * zoom - anchor.x;
    frame.scrollTop = surface.offsetTop + point.y * zoom - anchor.y;
  }, [camera, vertical]);

  const zoomBy = useCallback((factor: number, anchor?: Point) => {
    const frame = viewport.current;
    const surface = sheet.current;
    if (!frame || !surface) return;
    const at = anchor ?? {
      x: frame.clientWidth / 2,
      y: frame.clientHeight / 2,
    };
    const x = frame.scrollLeft + at.x - surface.offsetLeft;
    const y = frame.scrollTop + at.y - surface.offsetTop;
    setCamera((current) => {
      const zoom = clamp(current.zoom * factor);
      if (zoom === current.zoom) return current;
      return {
        zoom,
        anchor: at,
        point: { x: x / current.zoom, y: y / current.zoom },
      };
    });
  }, []);

  useEffect(() => {
    const frame = viewport.current;
    if (!frame || vertical) return;
    function wheel(event: WheelEvent) {
      if (!event.deltaY) return;
      event.preventDefault();
      const rect = frame!.getBoundingClientRect();
      zoomBy(event.deltaY < 0 ? ZOOM_STEP : 1 / ZOOM_STEP, {
        x: event.clientX - rect.left,
        y: event.clientY - rect.top,
      });
    }
    frame.addEventListener("wheel", wheel, { passive: false });
    return () => frame.removeEventListener("wheel", wheel);
  }, [vertical, enabled, zoomBy]);

  function reset() {
    const frame = viewport.current;
    if (!frame) return;
    const { width, height } = size;
    setCamera({
      zoom: clamp(
        Math.min(
          1,
          frame.clientWidth / (width || 1),
          frame.clientHeight / (height || 1),
        ),
      ),
      point: { x: width / 2, y: height / 2 },
      anchor: { x: frame.clientWidth / 2, y: frame.clientHeight / 2 },
    });
  }

  function focusNode(node: HTMLElement) {
    const frame = viewport.current;
    const element = board.current;
    node.focus({ preventScroll: true });
    if (vertical || !frame || !element) {
      node.scrollIntoView?.({ block: "nearest", inline: "nearest" });
      return;
    }
    const bounds = element.getBoundingClientRect();
    const rect = node.getBoundingClientRect();
    setCamera({
      zoom: Math.max(camera.zoom, 0.85),
      point: {
        x: (rect.left - bounds.left + rect.width / 2) / camera.zoom,
        y: (rect.top - bounds.top + rect.height / 2) / camera.zoom,
      },
      anchor: { x: frame.clientWidth / 2, y: frame.clientHeight / 2 },
    });
  }

  function pointerDown(event: PointerEvent<HTMLDivElement>) {
    if (
      vertical ||
      event.button !== 0 ||
      event.pointerType === "touch" ||
      !(event.target instanceof Element) ||
      event.target.closest("a, button, .map-edge-label")
    )
      return;
    const frame = event.currentTarget;
    drag.current = {
      id: event.pointerId,
      x: event.clientX,
      y: event.clientY,
      scrollX: frame.scrollLeft,
      scrollY: frame.scrollTop,
    };
    frame.setPointerCapture(event.pointerId);
    setDragging(true);
  }

  function pointerMove(event: PointerEvent<HTMLDivElement>) {
    const start = drag.current;
    if (!start || event.pointerId !== start.id) return;
    event.currentTarget.scrollLeft = start.scrollX + start.x - event.clientX;
    event.currentTarget.scrollTop = start.scrollY + start.y - event.clientY;
  }

  function endDrag(event: PointerEvent<HTMLDivElement>) {
    if (drag.current?.id !== event.pointerId) return;
    drag.current = null;
    setDragging(false);
  }

  return {
    board,
    sheet,
    viewport,
    size,
    zoom: camera.zoom,
    canZoomIn: camera.zoom < MAX_ZOOM,
    canZoomOut: camera.zoom > MIN_ZOOM,
    zoomIn: () => zoomBy(ZOOM_STEP),
    zoomOut: () => zoomBy(1 / ZOOM_STEP),
    reset,
    focusNode,
    dragging,
    pan: {
      onPointerDown: pointerDown,
      onPointerMove: pointerMove,
      onPointerUp: endDrag,
      onPointerCancel: endDrag,
      onLostPointerCapture: endDrag,
    },
  };
}
