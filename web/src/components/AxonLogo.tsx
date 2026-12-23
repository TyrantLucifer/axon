interface Props {
  size?: number;
  className?: string;
}

export function AxonLogo({ size = 32, className = "" }: Props) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 64 64"
      fill="none"
      className={className}
      aria-hidden="true"
    >
      <defs>
        <linearGradient id="axon-mark-bg" x1="8" y1="6" x2="56" y2="58" gradientUnits="userSpaceOnUse">
          <stop offset="0%" stopColor="#3B5BDB" />
          <stop offset="100%" stopColor="#5C7CFA" />
        </linearGradient>
        <linearGradient id="axon-mark-stroke" x1="32" y1="12" x2="32" y2="52" gradientUnits="userSpaceOnUse">
          <stop offset="0%" stopColor="#FFFFFF" />
          <stop offset="100%" stopColor="#DBE4FF" />
        </linearGradient>
      </defs>
      <rect x="4" y="4" width="56" height="56" rx="16" fill="url(#axon-mark-bg)" />
      <rect x="4.75" y="4.75" width="54.5" height="54.5" rx="15.25" stroke="#FFFFFF" strokeOpacity="0.18" strokeWidth="1.5" />
      <path
        d="M19 47L32 17L45 47"
        stroke="url(#axon-mark-stroke)"
        strokeWidth="4.5"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
      <path d="M23.5 37H40.5" stroke="#BAC8FF" strokeWidth="3.6" strokeLinecap="round" />
      <circle cx="32" cy="17" r="4" fill="#FFFFFF" />
      <circle cx="19" cy="47" r="3.2" fill="#EDF2FF" />
      <circle cx="45" cy="47" r="3.2" fill="#EDF2FF" />
      <circle cx="32" cy="37" r="2.8" fill="#FFFFFF" />
    </svg>
  );
}
