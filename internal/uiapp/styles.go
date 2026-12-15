package uiapp

import s "github.com/egoist/mygo/style"

var (
	stFill = s.Of(s.Width(s.Fill), s.Height(s.Fill))

	stPane = s.Of(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(s.Palette.Background),
	)

	// Elevated crisp Bento card (Warm Stone + Airy Floating aesthetics from mygo-harness).
	stCard = s.Of(
		s.Width(s.Fill),
		s.Padding(16, 18),
		s.Gap(10),
		s.Radius(16),
		s.Background(s.Palette.Surface),
		s.BorderWidth(1),
		s.BorderColor(s.Palette.Border),
		s.Shadow(s.BoxShadow{Y: 2, Blur: 10, Color: s.RGBA(15, 23, 42, 0.045)}),
	)

	stCardInset = s.Of(
		s.Width(s.Fill),
		s.Padding(12, 14),
		s.Gap(6),
		s.Radius(14),
		s.Background(s.Palette.Surface),
		s.BorderWidth(1),
		s.BorderColor(s.Palette.Border),
		s.Shadow(s.BoxShadow{Y: 1, Blur: 6, Color: s.RGBA(15, 23, 42, 0.04)}),
	)

	stUserBubble = s.Of(
		s.MaxWidth(620),
		s.Padding(12, 16),
		s.Gap(6),
		s.Radius(18),
		s.Background(s.Palette.Surface),
		s.BorderWidth(1),
		s.BorderColor(s.Palette.Border),
		s.Shadow(s.BoxShadow{Y: 1, Blur: 6, Color: s.RGBA(15, 23, 42, 0.04)}),
	)

	stAsstBlock = s.Of(
		s.Width(s.Fill),
		s.Gap(8),
		s.Padding(4, 2),
	)

	stComposerCard = s.Of(
		s.Width(s.Fill),
		s.Padding(12, 14),
		s.Gap(8),
		s.Radius(18),
		s.Background(s.Palette.Surface),
		s.BorderWidth(1),
		s.BorderColor(s.Palette.Border),
		s.Shadow(s.BoxShadow{Y: 4, Blur: 18, Color: s.RGBA(15, 23, 42, 0.06)}),
	)

	stMonoSmall = s.Of(
		s.FontSize(11),
		s.TextColor(s.Palette.TextMuted),
	)

	stGhostBtn = s.Of(
		s.Padding(5, 10),
		s.Radius(999),
		s.FontSize(11),
		s.Background(s.Transparent),
		s.BorderWidth(0),
		s.TextColor(s.Palette.TextMuted),
		s.Hover(s.Background(s.Palette.SurfaceHover), s.TextColor(s.Palette.Text)),
	)

	// stRowBtn renders a consistent secondary pill action button inside list rows and cards
	// with explicit foreground & background so selected rows never invert its text color.
	stRowBtn = s.Of(
		s.Padding(5, 11),
		s.Radius(999),
		s.FontSize(11),
		s.FontWeight(s.Medium),
		s.Background(s.Palette.Background),
		s.BorderWidth(1),
		s.BorderColor(s.Palette.Border),
		s.TextColor(s.Palette.Text),
		s.Hover(s.Background(s.Palette.SurfaceHover), s.BorderColor(s.Palette.BorderStrong)),
	)

	stPillBtn = s.Of(
		s.Padding(5, 12),
		s.Radius(999),
		s.FontSize(11),
		s.FontWeight(s.Medium),
		s.Background(s.Palette.Surface),
		s.BorderWidth(1),
		s.BorderColor(s.Palette.Border),
		s.TextColor(s.Palette.Text),
		s.Hover(s.Background(s.Palette.SurfaceHover)),
	)

	// High-contrast ink pill CTA (light: deep ink #14151A, dark: crisp off-white #F4F4F5).
	stInkPillBtn = s.Of(
		s.Padding(6, 14),
		s.Radius(999),
		s.FontSize(12),
		s.FontWeight(s.Semibold),
		s.Background(s.LightDark(s.Hex("#14151A"), s.Hex("#F4F4F5"))),
		s.TextColor(s.LightDark(s.Hex("#FFFFFF"), s.Hex("#14151A"))),
		s.BorderWidth(0),
		s.Hover(s.Background(s.LightDark(s.Hex("#27272A"), s.Hex("#E4E4E7")))),
	)

	stSessionRow = s.Of(
		s.Width(s.Fill),
		s.Justify(s.Start),
		s.Padding(7, 10),
		s.Radius(10),
		s.Background(s.Transparent),
		s.BorderWidth(0),
		s.TextColor(s.Palette.Text),
		s.Hover(s.Background(s.Palette.SurfaceHover)),
	)

	// Signature high-contrast ink-black active sidebar pill (matches mygo-harness Warm Stone).
	stNavActiveInk = s.Of(
		s.Background(s.LightDark(s.Hex("#18181B"), s.Hex("#F4F4F5"))),
		s.TextColor(s.LightDark(s.Hex("#FFFFFF"), s.Hex("#18181B"))),
		s.FontWeight(s.Semibold),
		s.Hover(s.Background(s.LightDark(s.Hex("#27272A"), s.Hex("#E4E4E7")))),
	)

	stDropOverlay = s.Of(
		s.Width(s.Fill),
		s.Padding(16, 20),
		s.Radius(16),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Background(s.Palette.Selection),
		s.BorderWidth(2),
		s.BorderColor(s.Palette.Accent),
	)

	stToolRow = s.Of(
		s.Width(s.Fill),
		s.Padding(9, 12),
		s.Gap(8),
		s.Radius(12),
		s.Background(s.Palette.Surface),
		s.BorderWidth(1),
		s.BorderColor(s.Palette.Border),
	)

	stErrorBanner = s.Of(
		s.Width(s.Fill),
		s.Padding(11, 15),
		s.Gap(4),
		s.Radius(14),
		s.Background(s.LightDark(s.Hex("#FEF2F2"), s.Hex("#2A1418"))),
		s.BorderWidth(1),
		s.BorderColor(s.LightDark(s.Hex("#FECACA"), s.Hex("#7F1D1D"))),
	)

	stSuccessBanner = s.Of(
		s.Width(s.Fill),
		s.Padding(12, 16),
		s.Gap(6),
		s.Radius(14),
		s.Background(s.LightDark(s.Hex("#F0FDF4"), s.Hex("#11241A"))),
		s.BorderWidth(1),
		s.BorderColor(s.LightDark(s.Hex("#BBF7D0"), s.Hex("#166534"))),
		s.Shadow(s.BoxShadow{Y: 1, Blur: 6, Color: s.RGBA(21, 128, 61, 0.05)}),
	)

	stDirectBanner = s.Of(
		s.Width(s.Fill),
		s.Padding(12, 16),
		s.Gap(6),
		s.Radius(14),
		s.Background(s.Palette.Surface),
		s.BorderWidth(1),
		s.BorderColor(s.Palette.Border),
		s.Shadow(s.BoxShadow{Y: 1, Blur: 6, Color: s.RGBA(15, 23, 42, 0.035)}),
	)

	stWarningBanner = s.Of(
		s.Width(s.Fill),
		s.Padding(12, 16),
		s.Gap(6),
		s.Radius(14),
		s.Background(s.LightDark(s.Hex("#FFFBEB"), s.Hex("#28200D"))),
		s.BorderWidth(1),
		s.BorderColor(s.LightDark(s.Hex("#FDE68A"), s.Hex("#854D0E"))),
	)

	stTitle       = s.Of(s.FontSize(16), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
	stSectionH    = s.Of(s.FontSize(14), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
	stSectionCaps = s.Of(s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
	stMuted       = s.Of(s.FontSize(12), s.TextColor(s.Palette.TextMuted))

	// Soft pastel semantic pills (light/dark calibrated for effortless scanning).
	stSoftSuccess = s.Of(
		s.Padding(2, 8),
		s.Radius(999),
		s.FontSize(11),
		s.FontWeight(s.Semibold),
		s.Background(s.LightDark(s.Hex("#E8F8EE"), s.Hex("#132F21"))),
		s.TextColor(s.LightDark(s.Hex("#15803D"), s.Hex("#4ADE80"))),
	)
	stSoftDanger = s.Of(
		s.Padding(2, 8),
		s.Radius(999),
		s.FontSize(11),
		s.FontWeight(s.Semibold),
		s.Background(s.LightDark(s.Hex("#FCE8EC"), s.Hex("#33161E"))),
		s.TextColor(s.LightDark(s.Hex("#BE123C"), s.Hex("#FB7185"))),
	)
	stSoftWarning = s.Of(
		s.Padding(2, 8),
		s.Radius(999),
		s.FontSize(11),
		s.FontWeight(s.Semibold),
		s.Background(s.LightDark(s.Hex("#FEF4D7"), s.Hex("#33270F"))),
		s.TextColor(s.LightDark(s.Hex("#A16207"), s.Hex("#FBBF24"))),
	)
	stSoftInfo = s.Of(
		s.Padding(2, 8),
		s.Radius(999),
		s.FontSize(11),
		s.FontWeight(s.Semibold),
		s.Background(s.LightDark(s.Hex("#E8F0FE"), s.Hex("#16233B"))),
		s.TextColor(s.LightDark(s.Hex("#1D4ED8"), s.Hex("#60A5FA"))),
	)
	stSoftMuted = s.Of(
		s.Padding(2, 8),
		s.Radius(999),
		s.FontSize(11),
		s.FontWeight(s.Medium),
		s.Background(s.LightDark(s.Hex("#EFEFED"), s.Hex("#27272A"))),
		s.TextColor(s.Palette.TextMuted),
	)

	// Refined semantic badge styles (pastel pill aesthetic).
	stBadgeAccent  = stSoftInfo
	stBadgeSuccess = stSoftSuccess
	stBadgeWarning = stSoftWarning
	stBadgeDanger  = stSoftDanger
)
