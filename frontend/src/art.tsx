/** 首页矢量插画。分层等距网关、端点和连接线直接使用 SVG，缩放时保持边缘锐利。 */
export function StackArt() {
  return (
    <svg className="art" viewBox="0 0 580 460" aria-hidden="true">
      <defs>
        <pattern id="dots" width="18" height="18" patternUnits="userSpaceOnUse">
          <circle cx="1" cy="1" r="1.15" fill="#8274b8" opacity=".34" />
        </pattern>
        <radialGradient id="fade">
          <stop offset=".38" stopColor="white" />
          <stop offset="1" stopColor="white" stopOpacity="0" />
        </radialGradient>
        <mask id="mask">
          <ellipse cx="290" cy="230" rx="310" ry="235" fill="url(#fade)" />
        </mask>
        <linearGradient id="glass" x2=".8" y2="1">
          <stop stopColor="#fcfcff" />
          <stop offset="1" stopColor="#dcdafe" />
        </linearGradient>
        <linearGradient id="side">
          <stop stopColor="#e1ddff" />
          <stop offset=".5" stopColor="#cac4f8" />
          <stop offset=".53" stopColor="#aaa0f1" />
          <stop offset="1" stopColor="#e2dffe" />
        </linearGradient>
        <linearGradient id="deep">
          <stop stopColor="#714aff" />
          <stop offset=".495" stopColor="#4526cb" />
          <stop offset=".5" stopColor="#3110a4" />
          <stop offset="1" stopColor="#6337ee" />
        </linearGradient>
        <linearGradient id="top" x1="0" x2="1" y1="0" y2=".65">
          <stop stopColor="#bfaaff" />
          <stop offset=".52" stopColor="#7958ff" />
          <stop offset="1" stopColor="#5328ec" />
        </linearGradient>
        <filter id="blur" x="-50%" y="-100%" width="200%" height="300%">
          <feGaussianBlur stdDeviation="19" />
        </filter>
        <path
          id="plate"
          d="M136 176Q118 166 136 156L272 82Q290 72 308 82L444 156Q462 166 444 176L308 250Q290 260 272 250Z"
        />
        <path
          id="edge"
          d="M127 166V187Q127 193 136 198L272 272Q290 282 308 272L444 198Q453 193 453 187V166Z"
        />
        <g id="layer">
          <use href="#edge" fill="url(#side)" stroke="#b1a5f2" />
          <use href="#plate" fill="url(#glass)" stroke="#fff" strokeWidth="2" />
          <path
            d="M155 200l27 15m9 5 5 3"
            stroke="#fff"
            strokeLinecap="round"
            strokeWidth="4"
          />
          <path
            d="M401 211l24-13"
            stroke="#978ce8"
            strokeWidth="5"
            strokeLinecap="round"
          />
        </g>
      </defs>
      <g mask="url(#mask)">
        <rect width="580" height="460" fill="url(#dots)" />
        <g className="traces" stroke="#9381e6" strokeWidth="1.5" fill="none">
          <path
            d="M-10 70L580 390M-10 390L580 70M0 230L310 62 490 160 580 110M0 330L210 445 580 245M60 36L272 151 562 0"
            opacity=".4"
          />
          <path d="M-20 154L90 214V258L290 365 511 246V205L590 162M-10 320L90 266V205L275 105 490 221V280L600 340" />
        </g>
      </g>
      <ellipse
        cx="290"
        cy="327"
        rx="138"
        ry="58"
        fill="#6c4aee"
        opacity=".26"
        filter="url(#blur)"
      />
      <use href="#layer" y="110" />
      <use
        href="#plate"
        y="96"
        fill="#7041ff"
        opacity=".28"
        filter="url(#blur)"
      />
      <use className="middlePlate" href="#layer" y="55" />
      <use
        href="#plate"
        y="36"
        fill="#6d40ff"
        opacity=".55"
        filter="url(#blur)"
      />
      <g className="topPlate">
        <use href="#edge" fill="url(#deep)" />
        <use href="#plate" fill="url(#top)" stroke="#ac9aff" strokeWidth="2" />
        <path
          d="M153 196l32 17m10 5 5 3"
          stroke="#b4ffda"
          strokeWidth="4"
          strokeLinecap="round"
        />
        <path
          transform="matrix(2.9 -1.58 2.9 1.58 174 166)"
          fill="white"
          d="M6 15l5-6h22l-5 6h-8L11 27H5l9-12zm28 10-5 6H14l5-6h3l7-9h6l-7 9z"
        />
      </g>
      {[
        [90, 214],
        [511, 246],
        [90, 266],
        [490, 221],
        [204, 318],
        [390, 311],
      ].map(([x, y]) => (
        <g key={x + "-" + y}>
          <circle
            className="nodeHalo"
            cx={x}
            cy={y}
            r="9"
            fill="#9679ff"
            opacity=".18"
          />
          <circle
            cx={x}
            cy={y}
            r="4"
            fill="#7651fa"
            stroke="#fff"
            strokeWidth="1.5"
          />
        </g>
      ))}
    </svg>
  );
}
