import CoreGraphics

/// Where the single-tab title goes in the title bar.
public enum TitlePlacement {
    /// Centred in the bar, like a plain window title, while it clears the
    /// controls at the trailing edge. Otherwise it moves towards the leading
    /// edge, and is shortened only when the free space is too narrow.
    public static func span(title: CGFloat, bar: CGFloat, leading: CGFloat, controls: CGFloat,
                            gap: CGFloat = 10) -> (x: CGFloat, width: CGFloat) {
        let lo = leading + gap
        let hi = max(lo, bar - controls - gap)
        let width = min(title, hi - lo)
        return (min(max((bar - width) / 2, lo), hi - width), width)
    }
}
