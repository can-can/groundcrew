import type { ReactNode } from "react";

// The drawings of the airport, from above and with their nose up. The onboarding and the
// page Now use them. Their colours are classes (styles/planes.css and the onboarding); the
// tail of a plane has the colour of its agent program (--of).

export const Plane = () => (
  <>
    <path
      className="wing"
      d="M-8 62-10 64-31 77Q-34 79-34 82V88Q-34 90-32 90L-6.5 83-4 82H4L6.5 83 32 90Q34 90 34 88V82Q34 79 31 77L10 64 8 62Z"
    />
    <path
      className="tail"
      d="M-26 73.905-31 77Q-34 79-34 82V88Q-34 90-32 90L-24.5 87.941ZM26 73.905 31 77Q34 79 34 82V88Q34 90 32 90L24.5 87.941Z"
    />
    <path className="shade" d="M8 62 10 64 31 77Q34 79 34 82V88Q34 90 32 90L6.5 83 4 82Z" />
    <path
      className="wing"
      d="M-9-24-11-23-20-19-35-12-83 15-88 11Q-90 10-90 13V23Q-90 25-88 25H-79L-37 22-25 18-11 17H11L25 18 37 22 79 25H88Q90 25 90 23V13Q90 10 88 11L83 15 35-12 20-19 11-23 9-24Z"
    />
    <path
      className="shade"
      d="M9-24 11-23 20-19 35-12 83 15 88 11Q90 10 90 13V23Q90 25 88 25H79L37 22 25 18 11 17H9Z"
    />
    <path className="rib" d="M-77 22-37 19-21 14M77 22 37 19 21 14" />
    <path
      className="tail"
      d="M-83 15-88 11Q-90 10-90 13V23Q-90 25-88 25H-84L-86 22ZM83 15 88 11Q90 10 90 13V23Q90 25 88 25H84L86 22Z"
    />
    <path
      className="engine"
      d="M-20-25Q-20-34-27.5-35-35-34-35-25V-8Q-35-3-30-3H-25Q-20-3-20-8ZM20-25Q20-34 27.5-35 35-34 35-25V-8Q35-3 30-3H25Q20-3 20-8Z"
    />
    <path
      className="dark"
      d="M-33.8-30.92Q-32-34.4-27.5-35-23-34.4-21.2-30.92Q-27.5-32.8-33.8-30.92ZM21.2-30.92Q23-34.4 27.5-35 32-34.4 33.8-30.92Q27.5-32.8 21.2-30.92Z"
    />
    <path className="wing" d="M-33-26Q-31-28-29-28V-8H-33ZM22-26Q24-28 26-28V-8H22Z" />
    <path
      className="body"
      d="M0-96C-5-96-11-78-11-63V51C-11 55-10.5 60-10 64-9.7 68-9 72-8.5 75-8 78-7.3 81-6.5 83-5 89-3 94-1 97Q-.5 98 0 98T1 97C3 94 5 89 6.5 83 7.3 81 8 78 8.5 75 9 72 9.7 68 10 64 10.5 60 11 55 11 51V-63C11-78 5-96 0-96Z"
    />
    <path
      className="tail"
      d="M-11 48Q-1 45 11 51C11 55 10.5 60 10 64 9.7 68 9 72 8.5 75 8 78 7.3 81 6.5 83 5 89 3 94 1 97Q.5 98 0 98T-1 97C-3 94-5 89-6.5 83-7.3 81-8 78-8.5 75-9 72-9.7 68-10 64-10.5 60-11 55-11 51Z"
    />
    <path
      className="shade"
      d="M0-96C5-96 11-78 11-63V51C11 55 10.5 60 10 64 9.7 68 9 72 8.5 75 8 78 7.3 81 6.5 83 5 89 3 94 1 97Q.5 98 0 98C3 90 5.5 76 5.5 52V-62Q5.5-84 0-96Z"
    />
    <path className="glass" d="M-6.7-77Q0-84.5 6.7-77L8-72Q0-76-8-72Z" />
    <path className="tail" d="M0 46Q2 53 2.5 62L4.5 85Q4.7 90 1.5 93H-1.5Q-4.7 90-4.5 85L-2.5 62Q-2 53 0 46Z" />
    <path className="shade" d="M0 46Q2 53 2.5 62L4.5 85Q4.7 90 1.5 93H-1.5Q-4.7 90-4.5 85L-2.5 62Q-2 53 0 46Z" />
    <path className="shade" d="M0 46Q2 53 2.5 62L4.5 85Q4.7 90 1.5 93H0Z" />
  </>
);
export const PlaneShadow = () => (
  <path
    className="cast"
    d="M0-96C5-96 11-78 11-63V-23L20-19V-25Q20-34 27.5-35 35-34 35-25V-12L83 15 88 11Q90 10 90 13V23Q90 25 88 25H79L37 22 25 18 11 17V51C11 55 10.5 60 10 64L31 77Q34 79 34 82V88Q34 90 32 90L6.5 83C5 89 3 94 1 97Q.5 98 0 98T-1 97C-3 94-5 89-6.5 83L-32 90Q-34 90-34 88V82Q-34 79-31 77L-10 64C-10.5 60-11 55-11 51V17L-25 18-37 22-79 25H-88Q-90 25-90 23V13Q-90 10-88 11L-83 15-35-12V-25Q-35-34-27.5-35-20-34-20-25V-19L-11-23V-63C-11-78-5-96 0-96Z"
  />
);
/** PlaneIcon is a plane alone, for the head of a task. */
export const PlaneIcon = ({ program }: { program: string }) => (
  <svg viewBox="-96 -100 192 204" className="planes" data-program={program} aria-hidden="true">
    <Plane />
  </svg>
);
/** Tower is the broker. */
export const Tower = () => (
  <>
    <circle className="cast" cx="8" cy="10" r="48" />
    <circle className="stone" cx="0" cy="0" r="48" />
    <path className="shade" d="M0-48A48 48 0 0 1 0 48H-6C19 43 39 23 40-3 41-23 25-41 0-48Z" />
    <path className="engine" d="M-17-41H17L41-17V17L17 41H-17L-41 17V-17Z" />
    <path className="glass" d="M-16-38H16L11-25H-11Z" />
    <path className="glass" d="M18-37 37-18 25-11 12-24Z" />
    <path className="glass" d="M38-16V16L25 11V-11Z" />
    <path className="glass" d="M37 18 18 37 12 24 25 11Z" />
    <path className="glass" d="M16 38H-16L-11 25H11Z" />
    <path className="glass" d="M-18 37-37 18-25 11-12 24Z" />
    <path className="glass" d="M-38 16V-16L-25-11V11Z" />
    <path className="glass" d="M-37-18-18-37-12-24-25-11Z" />
    <path className="stone" d="M-11-27H11L27-11V11L11 27H-11L-27 11V-11Z" />
    <path className="shade" d="M11-27 27-11V11L11 27H-11L-15 23H10L22 9V-10Z" />
    <circle className="engine" cx="4" cy="-2" r="6" />
    <rect className="dark" x="2.5" y="-17" width="3" height="18" rx="1.5" />
    <rect className="dark" x="-4" y="-13" width="16" height="2" rx="1" />
    <circle className="hi" cx="-12" cy="11" r="4.5" />
  </>
);
export const FuelTruck = () => (
  <>
    <rect className="engine" x="-10.5" y="-23" width="21" height="54" rx="3" />
    <rect className="dark" x="-12" y="-22" width="4" height="8" rx="1.5" />
    <rect className="dark" x="8" y="-22" width="4" height="8" rx="1.5" />
    <rect className="dark" x="-12" y="13" width="4" height="13" rx="1.5" />
    <rect className="dark" x="8" y="13" width="4" height="13" rx="1.5" />
    <rect className="hi" x="-11" y="-32" width="22" height="21" rx="4" />
    <path className="shade" d="M7-32Q11-32 11-28V-15Q11-11 7-11H5Q7-12 7-15Z" />
    <path className="glass" d="M-8-27Q0-29 8-27V-22Q0-23-8-22Z" />
    <rect className="body" x="-9.5" y="-9" width="19" height="32" rx="7" />
    <path className="shade" d="M2.5-9A7 7 0 0 1 9.5-2V16A7 7 0 0 1 2.5 23H0Q5 21 5 15V-2Q5-7 2.5-9Z" />
    <circle className="engine" cx="0" cy="-2.5" r="2.6" />
    <circle className="engine" cx="0" cy="10" r="2.6" />
    <rect className="dark" x="-4" y="24" width="8" height="6.5" rx="2" />
    <rect className="wing" x="-1.75" y="25" width="3.5" height="4.5" rx="1" />
    <path className="dark" d="M3 26H6Q8 26 8 28V30H6V29Q6 28 5 28H3Z" />
  </>
);
export const Carts = () => (
  <>
    <rect className="engine" x="-1.2" y="-17" width="2.4" height="39" rx="1" />
    <rect className="dark" x="-7" y="-26.5" width="14" height="8.5" rx="2" />
    <rect className="hi" x="-5.5" y="-30" width="11" height="15" rx="2.5" />
    <path className="shade" d="M3-30Q5.5-30 5.5-27.5V-17.5Q5.5-15 3-15H1.5Q3-16 3-18Z" />
    <rect className="glass" x="-3.5" y="-26" width="7" height="5.5" rx="1.2" />
    <rect className="dark" x="-9" y="-7" width="18" height="9" rx="2" />
    <rect className="wing" x="-8" y="-11" width="16" height="18" rx="2" />
    <path className="shade" d="M5-11H6Q8-11 8-9V5Q8 7 6 7H-6Q-8 7-8 5V4H4Q5 4 5 3Z" />
    <rect fill="#2f6fb0" x="-6" y="-9" width="7" height="10.5" rx="1.1" />
    <rect fill="#a4432c" x="2" y="-8" width="4" height="6.5" rx="1" />
    <rect className="dark" x="2" y="-.5" width="4" height="4.5" rx="1" />
    <rect className="dark" x="-9" y="16" width="18" height="9" rx="2" />
    <rect className="wing" x="-8" y="12" width="16" height="18" rx="2" />
    <path className="shade" d="M5 12H6Q8 12 8 14V28Q8 30 6 30H-6Q-8 30-8 28V27H4Q5 27 5 26Z" />
    <rect fill="#a4432c" x="-5.5" y="14" width="11" height="6.5" rx="1.1" />
    <rect fill="#2f6fb0" x="-5.5" y="22" width="7.5" height="5" rx="1" />
  </>
);
/** Van is a connected service: its letter and its colour are on the roof. */
export const Van = ({ roof, letter }: { roof: ReactNode; letter: ReactNode }) => (
  <>
    <path
      className="cast"
      d="M-5-27H11Q15-27 15-22V-15Q16-15 16-14V-12Q16-11 15-11V29Q15 35 10 35H-4Q-9 35-9 29V-11Q-10-11-10-12V-14Q-10-15-9-15V-22Q-9-27-5-27Z"
    />
    <path
      className="body"
      d="M-8-31H8Q12-31 12-26V-19Q13-19 13-18V-16Q13-15 12-15V25Q12 31 7 31H-7Q-12 31-12 25V-15Q-13-15-13-16V-18Q-13-19-12-19V-26Q-12-31-8-31Z"
    />
    <path className="wing" d="M-10-27Q0-30 10-27V-24Q0-27-10-24Z" />
    <path className="glass" d="M-9-23Q0-26 9-23L10-16Q0-18-10-16Z" />
    <path
      className="dark"
      d="M-10-19H-12Q-13-19-13-18V-16Q-13-15-12-15H-10ZM10-19H12Q13-19 13-18V-16Q13-15 12-15H10Z"
    />
    {roof}
    <path
      className="shade"
      d="M8-31Q12-31 12-26V-19Q13-19 13-18V-16Q13-15 12-15V25Q12 31 7 31H4Q8 29 8 24V-26Q8-29 6-31Z"
    />
    <rect className="engine" x="-5" y="28" width="10" height="2" rx="1" />
    <rect className="hi" x="-10" y="27" width="3" height="2.5" rx="1" />
    <rect className="hi" x="7" y="27" width="3" height="2.5" rx="1" />
    {letter}
  </>
);
