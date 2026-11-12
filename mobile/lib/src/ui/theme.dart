import 'package:flutter/material.dart';
import 'package:flutter/physics.dart';

/// Gubern's tokens, from the Figma file "Gubern · Visual foundations":
/// four stepped surfaces, four text levels, one brand blue, and risk colours
/// that always come with an icon and a word. Glass is for controls only
/// (the tab bar, the decision bar), never for content.
@immutable
class GubernColors extends ThemeExtension<GubernColors> {
  const GubernColors({
    required this.canvas,
    required this.rail,
    required this.surface,
    required this.surfaceHigh,
    required this.surface3,
    required this.border,
    required this.divider,
    required this.text,
    required this.secondary,
    required this.muted,
    required this.disabled,
    required this.brand,
    required this.brandText,
    required this.brandPressed,
    required this.selected,
    required this.ai,
    required this.aiText,
    required this.ok,
    required this.warn,
    required this.warnText,
    required this.critical,
    required this.codePath,
    required this.glassBar,
    required this.glassDecision,
    required this.glassStroke,
    required this.ambient,
  });

  /// surface/0..3: the canvas, cards, insets (code, chips), raised
  /// (avatars, selected segments, counts).
  final Color canvas, rail, surface, surfaceHigh, surface3;

  /// The hairline around cards (6%) and dividers inside them (5%).
  final Color border, divider;

  /// text/primary, secondary, tertiary, disabled.
  final Color text, secondary, muted, disabled;

  /// brand/500; the brand as text and links (300 on dark); pressed (600);
  /// the selected tint (brand at 16%).
  final Color brand, brandText, brandPressed, selected;
  final Color ai, aiText;

  /// Risk: low, medium (with its readable text tone), high.
  final Color ok, warn, warnText, critical;
  final Color codePath;
  final Color glassBar, glassDecision, glassStroke;

  /// Whether the canvas carries the ambient light (the dark "instrument panel").
  final bool ambient;

  Color get high => critical;

  static const dark = GubernColors(
    canvas: Color(0xFF0A0B0E),
    rail: Color(0xFF0A0B0E),
    surface: Color(0xFF121418),
    surfaceHigh: Color(0xFF181B21),
    surface3: Color(0xFF20242C),
    border: Color(0x0FFFFFFF),
    divider: Color(0x0DFFFFFF),
    text: Color(0xFFF2F2F3),
    secondary: Color(0xFFB7BAC3),
    muted: Color(0xFF8B8F99),
    disabled: Color(0xFF5B5F69),
    brand: Color(0xFF378ADD),
    brandText: Color(0xFF6FB0F0),
    brandPressed: Color(0xFF2C74BD),
    selected: Color(0x29378ADD),
    ai: Color(0xFF534AB7),
    aiText: Color(0xFFA9A3EE),
    ok: Color(0xFF3FBF7F),
    warn: Color(0xFFE8A33D),
    warnText: Color(0xFFF0B55A),
    critical: Color(0xFFEF5B4F),
    codePath: Color(0xFFC9B98A),
    glassBar: Color(0x9E12141A),
    glassDecision: Color(0xC7101217),
    glassStroke: Color(0x17FFFFFF),
    ambient: true,
  );

  static const light = GubernColors(
    canvas: Color(0xFFF3F5F8),
    rail: Color(0xFFF3F5F8),
    surface: Color(0xFFFFFFFF),
    surfaceHigh: Color(0xFFF7F8FA),
    surface3: Color(0xFFEEF1F5),
    border: Color(0x12000000),
    divider: Color(0x0F000000),
    text: Color(0xFF0F1218),
    secondary: Color(0xFF3D434F),
    muted: Color(0xFF667080),
    disabled: Color(0xFFA0A7B4),
    brand: Color(0xFF2C74BD),
    brandText: Color(0xFF2C74BD),
    brandPressed: Color(0xFF235E9A),
    selected: Color(0x1F378ADD),
    ai: Color(0xFF4A42A8),
    aiText: Color(0xFF433B9C),
    ok: Color(0xFF1E8F5A),
    warn: Color(0xFFB7791F),
    warnText: Color(0xFF8F5E12),
    critical: Color(0xFFD23F34),
    codePath: Color(0xFF7A5B12),
    glassBar: Color(0xB8FFFFFF),
    glassDecision: Color(0xDBFFFFFF),
    glassStroke: Color(0x14000000),
    ambient: false,
  );

  /// Colour for an approval risk label ("LOW RISK", "HIGH RISK", ...).
  Color risk(String risk) {
    final r = risk.toUpperCase();
    if (r.startsWith('CRITICAL') || r.startsWith('HIGH')) return critical;
    if (r.startsWith('MEDIUM')) return warn;
    return ok;
  }

  /// The readable text colour for a risk (medium uses its lighter text tone).
  Color riskText(String risk) {
    final c = this.risk(risk);
    return c == warn ? warnText : c;
  }

  @override
  GubernColors copyWith() => this;

  @override
  GubernColors lerp(ThemeExtension<GubernColors>? other, double t) {
    final o = other as GubernColors?;
    if (o == null) return this;
    Color l(Color a, Color b) => Color.lerp(a, b, t)!;
    return GubernColors(
      canvas: l(canvas, o.canvas),
      rail: l(rail, o.rail),
      surface: l(surface, o.surface),
      surfaceHigh: l(surfaceHigh, o.surfaceHigh),
      surface3: l(surface3, o.surface3),
      border: l(border, o.border),
      divider: l(divider, o.divider),
      text: l(text, o.text),
      secondary: l(secondary, o.secondary),
      muted: l(muted, o.muted),
      disabled: l(disabled, o.disabled),
      brand: l(brand, o.brand),
      brandText: l(brandText, o.brandText),
      brandPressed: l(brandPressed, o.brandPressed),
      selected: l(selected, o.selected),
      ai: l(ai, o.ai),
      aiText: l(aiText, o.aiText),
      ok: l(ok, o.ok),
      warn: l(warn, o.warn),
      warnText: l(warnText, o.warnText),
      critical: l(critical, o.critical),
      codePath: l(codePath, o.codePath),
      glassBar: l(glassBar, o.glassBar),
      glassDecision: l(glassDecision, o.glassDecision),
      glassStroke: l(glassStroke, o.glassStroke),
      ambient: t < .5 ? ambient : o.ambient,
    );
  }
}

extension GubernTheme on BuildContext {
  GubernColors get g => Theme.of(this).extension<GubernColors>() ?? GubernColors.dark;
}

const sansFamily = 'FiraSans';
const monoFamily = 'FiraCode';

/// Corner radii (radius/* in the foundations).
class Radii {
  static const xs = 6.0, sm = 10.0, code = 12.0, md = 14.0, tile = 16.0, lg = 18.0, xl = 22.0, xxl = 28.0, pill = 999.0;
}

/// The type scale (Typography in the foundations). Colour comes from the caller.
class Type {
  static const display = TextStyle(fontFamily: sansFamily, fontSize: 34, height: 40 / 34, fontWeight: FontWeight.w700, letterSpacing: -.6);
  static const title1 = TextStyle(fontFamily: sansFamily, fontSize: 28, height: 34 / 28, fontWeight: FontWeight.w700, letterSpacing: -.4);
  static const title2 = TextStyle(fontFamily: sansFamily, fontSize: 22, height: 28 / 22, fontWeight: FontWeight.w700, letterSpacing: -.2);
  static const headline = TextStyle(fontFamily: sansFamily, fontSize: 18, height: 24 / 18, fontWeight: FontWeight.w600);
  static const body = TextStyle(fontFamily: sansFamily, fontSize: 16, height: 23 / 16, fontWeight: FontWeight.w400);
  static const bodyStrong = TextStyle(fontFamily: sansFamily, fontSize: 16, height: 23 / 16, fontWeight: FontWeight.w600);
  static const callout = TextStyle(fontFamily: sansFamily, fontSize: 14, height: 20 / 14, fontWeight: FontWeight.w400);
  static const calloutStrong = TextStyle(fontFamily: sansFamily, fontSize: 14, height: 20 / 14, fontWeight: FontWeight.w600);
  static const caption = TextStyle(fontFamily: sansFamily, fontSize: 12, height: 16 / 12, fontWeight: FontWeight.w500, letterSpacing: .2);
  static const captionStrong = TextStyle(fontFamily: sansFamily, fontSize: 12, height: 16 / 12, fontWeight: FontWeight.w600, letterSpacing: .2);
  static const overline = TextStyle(fontFamily: sansFamily, fontSize: 11, height: 14 / 11, fontWeight: FontWeight.w600, letterSpacing: .8);
  static const code = TextStyle(fontFamily: monoFamily, fontSize: 14, height: 21 / 14, fontWeight: FontWeight.w500);
  static const codeInline = TextStyle(fontFamily: monoFamily, fontSize: 14, height: 23 / 14, fontWeight: FontWeight.w400);
  static const codeSmall = TextStyle(fontFamily: monoFamily, fontSize: 12, height: 18 / 12, fontWeight: FontWeight.w500);
  static const codeLarge = TextStyle(fontFamily: monoFamily, fontSize: 24, height: 30 / 24, fontWeight: FontWeight.w500);
  static const stat = TextStyle(fontFamily: sansFamily, fontSize: 28, height: 32 / 28, fontWeight: FontWeight.w600);
}

TextStyle mono(BuildContext context, {double size = 13, Color? color, FontWeight weight = FontWeight.w400}) =>
    TextStyle(fontFamily: monoFamily, fontSize: size, height: 1.55, fontWeight: weight, color: color ?? context.g.text);

/// A curve that follows a spring from rest at 0 to rest at 1, so implicit
/// animations can use the named springs. [duration] is how long the spring
/// takes to settle; pair the two.
class SpringCurve extends Curve {
  SpringCurve(SpringDescription spring) : _sim = SpringSimulation(spring, 0, 1, 0, tolerance: const Tolerance(distance: .002, velocity: .02)) {
    var t = 0.0;
    while (!_sim.isDone(t) && t < 2) {
      t += 1 / 120;
    }
    _settle = t;
  }
  final SpringSimulation _sim;
  late final double _settle;

  Duration get duration => Duration(milliseconds: (_settle * 1000).round());

  @override
  double transformInternal(double t) => _sim.x(t * _settle);
}

/// Motion tokens (design brief, Part 3). Springs for anything the finger
/// touches or that moves in space; durations only for fades and colour.
/// Nothing wobbles more than once. Under Reduce Motion, movement becomes a
/// [reduced] cross-fade (see ui/motion.dart).
class Motion {
  /// Toggles, chips, press feedback, checkmarks.
  static const snapSpring = SpringDescription(mass: .8, stiffness: 520, damping: 34);

  /// Cards entering, the tab pill, the segment thumb.
  static const glideSpring = SpringDescription(mass: 1, stiffness: 300, damping: 30);

  /// Sheets and the decision bar.
  static const sheetSpring = SpringDescription(mass: 1.1, stiffness: 260, damping: 32);

  /// Large layout morphs (an approval row growing into Review).
  static const settleSpring = SpringDescription(mass: 1.2, stiffness: 180, damping: 26);

  /// The intro mark and success moments only: a small overshoot is allowed.
  static const gentleSpring = SpringDescription(mass: 1, stiffness: 120, damping: 20);

  static final snap = SpringCurve(snapSpring);
  static final glide = SpringCurve(glideSpring);
  static final sheet = SpringCurve(sheetSpring);
  static final settle = SpringCurve(settleSpring);
  static final gentle = SpringCurve(gentleSpring);

  /// Press highlight on.
  static const instant = Duration(milliseconds: 90);

  /// Fades, colour changes.
  static const quick = Duration(milliseconds: 160);

  /// Content cross-fades, chips appearing.
  static const base = Duration(milliseconds: 220);

  /// Screen-level fades.
  static const slow = Duration(milliseconds: 360);

  /// What movement becomes under Reduce Motion: an opacity cross-fade.
  static const reduced = Duration(milliseconds: 150);

  static const fast = quick;

  /// Things appearing (the default), leaving, and looping or cross-fading.
  static const out = Cubic(.16, 1, .3, 1);
  static const leave = Cubic(.4, 0, 1, 1);
  static const inOut = Cubic(.65, 0, .35, 1);
  static const curve = out;

  /// Lists entering: 28 ms apart, at most 8 children staggered.
  static const stagger = Duration(milliseconds: 28);
  static const maxStagger = 8;
}

ThemeData buildTheme(Brightness brightness) {
  final g = brightness == Brightness.dark ? GubernColors.dark : GubernColors.light;
  final scheme = ColorScheme(
    brightness: brightness,
    primary: g.brand,
    onPrimary: Colors.white,
    secondary: g.ai,
    onSecondary: Colors.white,
    error: g.critical,
    onError: Colors.white,
    surface: g.surface,
    onSurface: g.text,
    surfaceContainerHighest: g.surfaceHigh,
    outline: g.border,
    outlineVariant: g.border,
  );
  final base = ThemeData(useMaterial3: true, colorScheme: scheme, brightness: brightness, fontFamily: sansFamily);
  final t = base.textTheme.apply(bodyColor: g.text, displayColor: g.text, fontFamily: sansFamily);
  return base.copyWith(
    scaffoldBackgroundColor: g.canvas,
    extensions: [g],
    splashFactory: InkSparkle.splashFactory,
    textTheme: t.copyWith(
      displaySmall: Type.display.copyWith(color: g.text),
      headlineLarge: Type.title1.copyWith(color: g.text),
      headlineMedium: Type.title1.copyWith(color: g.text),
      headlineSmall: Type.title2.copyWith(color: g.text),
      titleLarge: Type.headline.copyWith(color: g.text),
      titleMedium: Type.bodyStrong.copyWith(color: g.text),
      bodyLarge: Type.body.copyWith(color: g.text),
      bodyMedium: Type.callout.copyWith(color: g.text, fontSize: 15, height: 1.5),
      bodySmall: Type.caption.copyWith(color: g.muted),
      labelLarge: Type.bodyStrong.copyWith(fontSize: 15),
    ),
    appBarTheme: AppBarTheme(
      backgroundColor: Colors.transparent,
      surfaceTintColor: Colors.transparent,
      foregroundColor: g.text,
      elevation: 0,
      scrolledUnderElevation: 0,
      centerTitle: true,
      titleTextStyle: Type.bodyStrong.copyWith(color: g.text),
    ),
    cardTheme: CardThemeData(color: g.surface, elevation: 0, margin: EdgeInsets.zero, shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(Radii.lg), side: BorderSide(color: g.border))),
    inputDecorationTheme: InputDecorationTheme(
      filled: true,
      fillColor: g.surfaceHigh,
      labelStyle: TextStyle(color: g.muted),
      hintStyle: TextStyle(color: g.muted),
      contentPadding: const EdgeInsets.symmetric(horizontal: 14, vertical: 14),
      border: OutlineInputBorder(borderRadius: BorderRadius.circular(Radii.md), borderSide: BorderSide(color: g.border)),
      enabledBorder: OutlineInputBorder(borderRadius: BorderRadius.circular(Radii.md), borderSide: BorderSide(color: g.border)),
      focusedBorder: OutlineInputBorder(borderRadius: BorderRadius.circular(Radii.md), borderSide: BorderSide(color: g.brand, width: 1.5)),
    ),
    filledButtonTheme: FilledButtonThemeData(
      style: FilledButton.styleFrom(
        backgroundColor: g.brand,
        foregroundColor: Colors.white,
        disabledBackgroundColor: g.surface3,
        minimumSize: const Size.fromHeight(52),
        shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(Radii.tile)),
        textStyle: Type.bodyStrong,
      ),
    ),
    outlinedButtonTheme: OutlinedButtonThemeData(
      style: OutlinedButton.styleFrom(
        foregroundColor: g.text,
        minimumSize: const Size.fromHeight(48),
        side: BorderSide(color: brightness == Brightness.dark ? const Color(0x24FFFFFF) : const Color(0x24000000)),
        shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(Radii.md)),
        textStyle: Type.bodyStrong,
      ),
    ),
    textButtonTheme: TextButtonThemeData(style: TextButton.styleFrom(foregroundColor: g.brandText, minimumSize: const Size(44, 44), textStyle: Type.body)),
    iconButtonTheme: IconButtonThemeData(style: IconButton.styleFrom(foregroundColor: g.secondary, minimumSize: const Size(44, 44))),
    bottomSheetTheme: BottomSheetThemeData(
      backgroundColor: g.surface,
      surfaceTintColor: Colors.transparent,
      showDragHandle: true,
      dragHandleColor: g.surface3,
      shape: const RoundedRectangleBorder(borderRadius: BorderRadius.vertical(top: Radius.circular(Radii.xxl))),
    ),
    dialogTheme: DialogThemeData(backgroundColor: g.surface, surfaceTintColor: Colors.transparent, shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(Radii.xl))),
    snackBarTheme: SnackBarThemeData(
      behavior: SnackBarBehavior.floating,
      backgroundColor: g.surface3,
      contentTextStyle: Type.callout.copyWith(color: g.text),
      shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(Radii.md), side: BorderSide(color: g.border)),
    ),
    dividerTheme: DividerThemeData(color: g.divider, thickness: 1, space: 1),
    chipTheme: ChipThemeData(
      backgroundColor: g.surfaceHigh,
      selectedColor: g.selected,
      side: BorderSide(color: g.border),
      labelStyle: Type.caption.copyWith(color: g.secondary),
      shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(Radii.xs)),
    ),
    switchTheme: SwitchThemeData(
      trackColor: WidgetStateProperty.resolveWith((s) => s.contains(WidgetState.selected) ? g.brand : g.surface3),
      thumbColor: const WidgetStatePropertyAll(Colors.white),
      trackOutlineColor: const WidgetStatePropertyAll(Colors.transparent),
    ),
    progressIndicatorTheme: ProgressIndicatorThemeData(color: g.brand, linearTrackColor: g.surface3),
    pageTransitionsTheme: const PageTransitionsTheme(builders: {
      TargetPlatform.android: FadeForwardsPageTransitionsBuilder(),
      TargetPlatform.iOS: CupertinoPageTransitionsBuilder(),
    }),
  );
}
