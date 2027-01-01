// The icons of the portal: one stroke, one weight, 24 by 24. A solid part is a small accent.
const icons = {
  now: (
    <>
      <path d="M16 5.072A8 8 0 1 0 15.061 19.391" />
      <line x1="12" y1="12" x2="18.928" y2="8" />
      <circle cx="16.5" cy="14.875" r="1.6" fill="currentColor" stroke="none" />
    </>
  ),
  tasks: (
    <>
      <path d="M4.25 5.75h15.5M10.5 12h9.25m-15.5 6.25h12.25" />
      <rect x="3.375" y="11.125" width="4.125" height="1.75" rx="0.875" fill="currentColor" stroke="none" />
    </>
  ),
  tools: (
    <>
      <path d="M15.5 5.75H11a3.5 3.5 0 0 0-3.5 3.5v5.5a3.5 3.5 0 0 0 3.5 3.5h4.5Z" />
      <path d="M4 12h3.5m8-2.375H20m-4.5 4.75H20" />
    </>
  ),
  machines: (
    <>
      <path d="M4.25 19.25V8.875L8 4.75h8l3.75 4.125V19.25Z" />
      <path d="M8 19.25v-7.75h8v7.75" />
    </>
  ),
  access: (
    <>
      <circle cx="8.625" cy="8.625" r="4.125" />
      <path d="M11.542 11.542l8.208 8.208m-5.25-5.25l3-3m0 6l2.625-2.625" />
    </>
  ),
  settings: (
    <>
      <circle cx="14.75" cy="7.5" r="2.5" />
      <circle cx="9.25" cy="16.5" r="2.5" />
      <path d="M4.25 7.5h8m5 0h2.5m-15.5 9h2.5m5 0h8" />
    </>
  ),
  setup: (
    <>
      <path d="M4.25 5.5 6 7.25l3-3.375m-4.75 7.875L6 13.5l3-3.375M4.25 18 6 19.75l3-3.375" />
      <path d="M13.25 5.75h6.5M13.25 12h6.5m-6.5 6.25h6.5" />
    </>
  ),
  platform: (
    <>
      <rect x="4.25" y="5.25" width="4.75" height="9" rx="1.25" />
      <rect x="15" y="9.75" width="4.75" height="9" rx="1.25" />
      <line x1="9" y1="9.75" x2="15" y2="14.25" />
    </>
  ),
  hosts: (
    <>
      <path d="M18.928 8a8 8 0 1 0 0 8" />
      <path d="M12 4a4 8 0 0 0 0 16" />
      <line x1="4" y1="12" x2="20" y2="12" />
    </>
  ),
  skills: (
    <>
      <path d="M12 7.5C9.75 5.5 7.25 5.125 4.25 5.75v12.5c3-0.625 5.5-0.25 7.75 1.75 2.25-2 4.75-2.375 7.75-1.75V5.75c-3-0.625-5.5-0.25-7.75 1.75Z" />
      <line x1="12" y1="7.5" x2="12" y2="20" />
    </>
  ),
  health: <path d="M4 12h3.25l2.125-6.25 4.25 12.5 2.125-6.25H20" />,
  browsers: (
    <>
      <rect x="4.25" y="5.25" width="15.5" height="13.5" rx="2" />
      <line x1="4.25" y1="10.25" x2="19.75" y2="10.25" />
    </>
  ),
  log: (
    <>
      <path d="M4.25 4.25h15.5M4.25 8.5H9m-4.75 4.25H6.5" />
      <circle cx="15" cy="15" r="5" />
      <path d="M14.125 14.125v1.75h1.75" />
    </>
  ),
  mac: (
    <>
      <rect x="4.25" y="4.5" width="15.5" height="10.5" rx="1.5" />
      <path d="M12 15v4.5m-3.75 0h7.5" />
      <circle cx="12" cy="11.25" r="0.875" fill="currentColor" stroke="none" />
    </>
  ),
  linux: (
    <>
      <rect x="6" y="4.25" width="12" height="15.5" rx="2" />
      <line x1="6" y1="10.25" x2="18" y2="10.25" />
      <circle cx="10" cy="15" r="0.875" fill="currentColor" stroke="none" />
    </>
  ),
  artifact: <path d="M5.75 4.25h7l5.5 5.5v10H5.75Zm7 0v5.5h5.5m-8.75 4.75h5" />,
  plus: <path d="M5.75 12h12.5M12 5.75v12.5" />,
  close: <path d="m7.25 7.25 9.5 9.5m0-9.5-9.5 9.5" />,
  go: <path d="m9.25 5.75 6 6.25-6 6.25" />,
  back: <path d="m14.75 5.75-6 6.25 6 6.25" />,
  ok: <path d="m5 12.25 4.625 4.625L19 7.5" />,
  lock: (
    <>
      <rect x="5" y="11" width="14" height="9" rx="2" />
      <path d="M8 11V7.5a4 4 0 0 1 8 0V11" />
    </>
  ),
  warn: (
    <>
      <line x1="12" y1="4.5" x2="12" y2="14" />
      <circle cx="12" cy="19.375" r="0.875" fill="currentColor" stroke="none" />
    </>
  ),
};
export type IconName = keyof typeof icons;

export const Icon = ({ name }: { name: IconName }) => (
  <svg className="ico" viewBox="0 0 24 24" aria-hidden="true">
    {icons[name]}
  </svg>
);

/** Logo is a runway with its two lights lines, on the green of the portal. */
export const Logo = () => (
  <svg viewBox="0 0 26 26" aria-hidden="true">
    <rect width="26" height="26" rx="6" fill="#1f7f5a" />
    <path d="M11 6.500 7 19.500M15 6.500l4 13" stroke="#ffc917" strokeWidth="3.2" strokeLinecap="round" fill="none" />
  </svg>
);
