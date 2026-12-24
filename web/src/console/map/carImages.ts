import carSvg from "../../map/car.svg?raw";
import { ACCENT, CAR_IDLE, GUEST } from "../../theme/ThemeProvider";

/** Oversampling, so a car stays crisp at any rotation and on a high-density screen. */
const PIXEL_RATIO = 2;

/** Map image IDs of the car in each colour it can take; the accent has one per theme. */
export const CAR_IMAGE = { idle: "car-idle", guest: "car-guest", night: "car-night", soft: "car-soft" } as const;

const COLORS: Record<keyof typeof CAR_IMAGE, string> = { idle: CAR_IDLE, guest: GUEST, ...ACCENT };

async function render(color: string): Promise<HTMLImageElement> {
  const root = new DOMParser().parseFromString(carSvg.replaceAll("currentColor", color), "image/svg+xml").documentElement;
  for (const side of ["width", "height"]) root.setAttribute(side, String(Number(root.getAttribute(side)) * PIXEL_RATIO));
  const image = new Image();
  image.src = `data:image/svg+xml,${encodeURIComponent(root.outerHTML)}`;
  await image.decode();
  return image;
}

/** Renders car.svg in every colour, as [image ID, image, pixel ratio]. */
export function loadCarImages(): Promise<[string, HTMLImageElement, number][]> {
  const kinds = Object.keys(CAR_IMAGE) as (keyof typeof CAR_IMAGE)[];
  return Promise.all(kinds.map(async (k) => [CAR_IMAGE[k], await render(COLORS[k]), PIXEL_RATIO]));
}
