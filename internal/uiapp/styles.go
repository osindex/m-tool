package uiapp

import s "github.com/egoist/mygo/style"

var (
	stFill = s.Of(s.Width(s.Fill), s.Height(s.Fill))

	stPane = s.Of(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(s.Palette.Background),
	)

	stCard = s.Of(
		s.Width(s.Fill),
		s.Padding(14, 16),
		s.Gap(8),
		s.Radius(10),
		s.Background(s.Palette.Surface),
		s.BorderWidth(1),
		s.BorderColor(s.Palette.Border),
	)

	stUserBubble = s.Of(
		s.MaxWidth(600),
		s.Padding(10, 14),
		s.Gap(6),
		s.Radius(14),
		s.Background(s.Palette.Surface),
		s.BorderWidth(1),
		s.BorderColor(s.Palette.Border),
	)

	stAsstBlock = s.Of(
		s.Width(s.Fill),
		s.Gap(8),
		s.Padding(4, 0),
	)

	stComposerCard = s.Of(
		s.Width(s.Fill),
		s.Padding(10, 12),
		s.Gap(8),
		s.Radius(12),
		s.Background(s.Palette.Surface),
		s.BorderWidth(1),
		s.BorderColor(s.Palette.Border),
	)

	stMonoSmall = s.Of(
		s.FontSize(11),
		s.TextColor(s.Palette.TextMuted),
	)

	stGhostBtn = s.Of(
		s.Padding(4, 9),
		s.Radius(6),
		s.FontSize(11),
		s.Background(s.Transparent),
		s.BorderWidth(0),
		s.TextColor(s.Palette.TextMuted),
		s.Hover(s.Background(s.Palette.SurfaceHover), s.TextColor(s.Palette.Text)),
	)

	// stRowBtn renders a consistent secondary action button inside list rows and cards
	// with explicit foreground & background so selected rows never invert its text color.
	stRowBtn = s.Of(
		s.Padding(4, 10),
		s.Radius(6),
		s.FontSize(11),
		s.Background(s.Palette.Background),
		s.BorderWidth(1),
		s.BorderColor(s.Palette.Border),
		s.TextColor(s.Palette.Text),
		s.Hover(s.Background(s.Palette.SurfaceHover), s.BorderColor(s.Palette.BorderStrong)),
	)

	stPillBtn = s.Of(
		s.Padding(4, 10),
		s.Radius(999),
		s.FontSize(11),
		s.Background(s.Palette.Surface),
		s.BorderWidth(1),
		s.BorderColor(s.Palette.Border),
		s.TextColor(s.Palette.Text),
		s.Hover(s.Background(s.Palette.SurfaceHover)),
	)

	stDropOverlay = s.Of(
		s.Width(s.Fill),
		s.Padding(16, 20),
		s.Radius(12),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Background(s.Palette.Selection),
		s.BorderWidth(2),
		s.BorderColor(s.Palette.Accent),
	)

	stToolRow = s.Of(
		s.Width(s.Fill),
		s.Padding(8, 12),
		s.Gap(8),
		s.Radius(8),
		s.Background(s.Palette.Background),
		s.BorderWidth(1),
		s.BorderColor(s.Palette.Border),
	)

	stErrorBanner = s.Of(
		s.Width(s.Fill),
		s.Padding(10, 14),
		s.Gap(4),
		s.Radius(8),
		s.Background(s.Palette.Surface),
		s.BorderWidth(0, 0, 0, 3),
		s.BorderColor(s.Palette.Danger),
	)

	stSuccessBanner = s.Of(
		s.Width(s.Fill),
		s.Padding(10, 14),
		s.Gap(6),
		s.Radius(8),
		s.Background(s.Palette.Surface),
		s.BorderWidth(1, 1, 1, 4),
		s.BorderColor(s.Palette.Success),
	)

	stDirectBanner = s.Of(
		s.Width(s.Fill),
		s.Padding(10, 14),
		s.Gap(6),
		s.Radius(8),
		s.Background(s.Palette.Surface),
		s.BorderWidth(1, 1, 1, 4),
		s.BorderColor(s.Palette.BorderStrong),
	)

	stWarningBanner = s.Of(
		s.Width(s.Fill),
		s.Padding(10, 14),
		s.Gap(6),
		s.Radius(8),
		s.Background(s.Palette.Surface),
		s.BorderWidth(1, 1, 1, 4),
		s.BorderColor(s.Palette.Warning),
	)

	stTitle    = s.Of(s.FontSize(14), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
	stSectionH = s.Of(s.FontSize(13), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
	stMuted    = s.Of(s.FontSize(12), s.TextColor(s.Palette.TextMuted))

	stBadgeAccent = s.Of(
		s.Background(s.Palette.Accent),
		s.TextColor(s.Palette.AccentText),
	)
	stBadgeSuccess = s.Of(
		s.Background(s.Palette.Success),
		s.TextColor(s.Palette.AccentText),
	)
	stBadgeWarning = s.Of(
		s.Background(s.Palette.Warning),
		s.TextColor(s.Palette.InverseText),
	)
	stBadgeDanger = s.Of(
		s.Background(s.Palette.Danger),
		s.TextColor(s.Palette.AccentText),
	)
)
