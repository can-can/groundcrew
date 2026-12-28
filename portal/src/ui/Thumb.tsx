import type { ReactNode } from "react";

// A small drawing of an artifact, by its type. It is a sign for the type, not a picture of
// the artifact. The colours are those of a sheet of paper, in both themes.

const lines = <path d="M10 30h104M10 39h96M10 48h100M10 57h60M10 70h88" stroke="#b9c4bc" strokeWidth="4" />;
const drawings: Record<string, ReactNode> = {
  page: (
    <>
      <rect x="10" y="12" width="60" height="8" fill="#16201b" />
      <rect x="10" y="30" width="104" height="22" rx="4" fill="#dcefe5" />
      <path d="M10 62h58M10 71h44" stroke="#b9c4bc" strokeWidth="4" />
      <rect x="82" y="60" width="32" height="14" rx="4" fill="#12694a" />
    </>
  ),
  docs: (
    <>
      <rect x="10" y="10" width="70" height="8" fill="#16201b" />
      {lines}
    </>
  ),
  slides: (
    <>
      <rect width="124" height="88" fill="#0f3a2c" />
      <rect x="12" y="26" width="76" height="12" fill="#ffc917" />
      <rect x="12" y="46" width="50" height="6" fill="#a9cbbb" />
      <circle cx="98" cy="62" r="14" fill="#1f7f5a" />
    </>
  ),
  sheets: (
    <>
      <rect x="10" y="12" width="104" height="14" fill="#dcefe5" />
      <path d="M10 12h104v64H10zM10 26h104M10 43h104M10 60h104M44 12v64M79 12v64" stroke="#89948d" strokeWidth="2.5" />
    </>
  ),
  data: (
    <>
      <rect x="10" y="10" width="46" height="7" fill="#16201b" />
      <path d="M10 76h104" stroke="#89948d" strokeWidth="3" />
      <path d="M20 76V54M40 76V40M60 76V48M80 76V30M100 76V22" stroke="#12694a" strokeWidth="12" />
    </>
  ),
  whiteboard: (
    <>
      <rect x="10" y="12" width="34" height="24" rx="4" fill="#ffc917" />
      <rect x="80" y="12" width="34" height="24" rx="4" fill="#dcefe5" />
      <rect x="46" y="54" width="34" height="24" rx="4" fill="#cfdcf0" />
      <path d="M44 24h36M27 36v30h19M97 36v30H80" stroke="#55625b" strokeWidth="3" />
    </>
  ),
  motion: (
    <>
      <rect x="10" y="12" width="104" height="64" rx="6" fill="#16201b" />
      <path d="M52 30v28l24-14Z" fill="#ffc917" />
    </>
  ),
  design: (
    <>
      <rect x="8" y="10" width="34" height="68" rx="6" fill="#e5e9e3" />
      <rect x="50" y="10" width="34" height="68" rx="6" fill="#dcefe5" />
      <path d="M92 20h24M92 30h18M92 40h22" stroke="#89948d" strokeWidth="4" />
    </>
  ),
};
drawings["design-system"] = drawings.design;

export const Thumb = ({ type }: { type: string }) => (
  <svg className="thumb" viewBox="0 0 124 88" fill="none" aria-hidden="true">
    <rect width="124" height="88" fill="#fff" />
    {drawings[type] || drawings.docs}
  </svg>
);
/** NoThumb is for a task with no artifact: its result is in the repository or in the transcript. */
export const NoThumb = () => (
  <svg className="thumb none" viewBox="0 0 124 88" fill="none" aria-hidden="true">
    <path d="M30 30 46 44 30 58M56 60h36" stroke="currentColor" strokeWidth="7" strokeLinecap="round" />
  </svg>
);
