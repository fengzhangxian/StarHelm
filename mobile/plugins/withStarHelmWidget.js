// Expo Config Plugin: injects StarHelm's complete TickTick-aligned Android Home Screen Widget suite:
//   1. 星舵待办清单 (4x3, resizable) — Time Scope switcher (今天/明天/最近7天/所有) + Status Filter strip + checkboxes + quick-add
//   2. 星舵月历视图 (4x4, resizable) — Interactive 7x6 monthly calendar grid + prev/today/next month + tap any day + day agenda + date quick-add
//   3. 星舵今日速览 (4x2, resizable) — Split date/stats block + top 3 interactive checklist items
//   4. 星舵快速添加 (4x1, resizable) — Frosted dark capsule bar for 1-tap quick-add, Today count, and Calendar jump
// Every widget ships with a dark-frosted API 31+ `android:previewLayout` so Samsung One UI / Android Widget Picker
// displays a real commercial-grade preview instead of a blank grid.
const fs = require('node:fs');
const path = require('node:path');
const {
  WIDGET_CONFIG_ACTIVITY_KT,
  WIDGET_QUICKADD_ACTIVITY_KT,
  WIDGET_CALENDAR_POPUP_ACTIVITY_KT,
  WIDGET_VIEW_PICKER_ACTIVITY_KT,
  WIDGET_SEARCH_ACTIVITY_KT,
} = require('./starhelmWidgetActivities');
const {
  WIDGET_MARKDOWN_RENDERER_KT,
  WIDGET_IMAGE_VIEWER_ACTIVITY_KT,
  WIDGET_RICH_TASK_DETAIL_ACTIVITY_KT,
  WIDGET_CELEBRATION_FX_KT,
  WIDGET_GLASS_HELPER_KT,
} = require('./starhelmWidgetMediaAndDetail');
const {
  WIDGET_SYNC_WORKER_KT,
  PUSH_SYNC_RECEIVER_KT,
} = require('./starhelmWidgetSyncWorker');

// ---------------------------------------------------------------------------
// Shared Drawables (Theme-Aware Frosted Glass + Crisp Vector Icons)
// ---------------------------------------------------------------------------

const WIDGET_BG_XML = `<?xml version="1.0" encoding="utf-8"?>
<shape xmlns:android="http://schemas.android.com/apk/res/android" android:shape="rectangle">
    <solid android:color="#E21C2029" />
    <corners android:radius="22dp" />
</shape>
`;

const WIDGET_BG_DARK_XML = `<?xml version="1.0" encoding="utf-8"?>
<shape xmlns:android="http://schemas.android.com/apk/res/android" android:shape="rectangle">
    <solid android:color="#FF1C2029" />
    <corners android:radius="22dp" />
</shape>
`;

const WIDGET_BG_AMOLED_XML = `<?xml version="1.0" encoding="utf-8"?>
<shape xmlns:android="http://schemas.android.com/apk/res/android" android:shape="rectangle">
    <solid android:color="#FF080A0E" />
    <corners android:radius="22dp" />
</shape>
`;

const WIDGET_BG_LIGHT_XML = `<?xml version="1.0" encoding="utf-8"?>
<shape xmlns:android="http://schemas.android.com/apk/res/android" android:shape="rectangle">
    <solid android:color="#FFF6F8FC" />
    <corners android:radius="22dp" />
</shape>
`;

const WIDGET_CAPSULE_BG_XML = `<?xml version="1.0" encoding="utf-8"?>
<shape xmlns:android="http://schemas.android.com/apk/res/android" android:shape="rectangle">
    <solid android:color="#E21C2029" />
    <corners android:radius="26dp" />
</shape>
`;

const WIDGET_CAPSULE_DARK_XML = `<?xml version="1.0" encoding="utf-8"?>
<shape xmlns:android="http://schemas.android.com/apk/res/android" android:shape="rectangle">
    <solid android:color="#FF1C2029" />
    <corners android:radius="26dp" />
</shape>
`;

const WIDGET_CAPSULE_AMOLED_XML = `<?xml version="1.0" encoding="utf-8"?>
<shape xmlns:android="http://schemas.android.com/apk/res/android" android:shape="rectangle">
    <solid android:color="#FF080A0E" />
    <corners android:radius="26dp" />
</shape>
`;

const WIDGET_CAPSULE_LIGHT_XML = `<?xml version="1.0" encoding="utf-8"?>
<shape xmlns:android="http://schemas.android.com/apk/res/android" android:shape="rectangle">
    <solid android:color="#FFF6F8FC" />
    <corners android:radius="26dp" />
</shape>
`;

const WIDGET_PILL_BG_XML = `<?xml version="1.0" encoding="utf-8"?>
<shape xmlns:android="http://schemas.android.com/apk/res/android" android:shape="rectangle">
    <solid android:color="#18FFFFFF" />
    <corners android:radius="14dp" />
</shape>
`;

const WIDGET_PILL_LIGHT_BG_XML = `<?xml version="1.0" encoding="utf-8"?>
<shape xmlns:android="http://schemas.android.com/apk/res/android" android:shape="rectangle">
    <solid android:color="#14161B26" />
    <corners android:radius="14dp" />
</shape>
`;

const WIDGET_PILL_ACTIVE_XML = `<?xml version="1.0" encoding="utf-8"?>
<shape xmlns:android="http://schemas.android.com/apk/res/android" android:shape="rectangle">
    <solid android:color="#334C8DFF" />
    <corners android:radius="14dp" />
</shape>
`;

const WIDGET_TODAY_CIRCLE_XML = `<?xml version="1.0" encoding="utf-8"?>
<shape xmlns:android="http://schemas.android.com/apk/res/android" android:shape="oval">
    <solid android:color="#4C8DFF" />
</shape>
`;

const WIDGET_CAL_CELL_SELECTED_XML = `<?xml version="1.0" encoding="utf-8"?>
<shape xmlns:android="http://schemas.android.com/apk/res/android" android:shape="rectangle">
    <solid android:color="#244C8DFF" />
    <stroke android:width="1dp" android:color="#994C8DFF" />
    <corners android:radius="8dp" />
</shape>
`;

const WIDGET_CAL_CELL_NORMAL_XML = `<?xml version="1.0" encoding="utf-8"?>
<shape xmlns:android="http://schemas.android.com/apk/res/android" android:shape="rectangle">
    <solid android:color="#08FFFFFF" />
    <corners android:radius="8dp" />
</shape>
`;

const WIDGET_CAL_CELL_LIGHT_NORMAL_XML = `<?xml version="1.0" encoding="utf-8"?>
<shape xmlns:android="http://schemas.android.com/apk/res/android" android:shape="rectangle">
    <solid android:color="#0A161B26" />
    <corners android:radius="8dp" />
</shape>
`;

const WIDGET_TAG_P5_XML = `<?xml version="1.0" encoding="utf-8"?>
<shape xmlns:android="http://schemas.android.com/apk/res/android" android:shape="rectangle">
    <solid android:color="#3DE5534B" />
    <corners android:radius="3.5dp" />
</shape>
`;

const WIDGET_TAG_P3_XML = `<?xml version="1.0" encoding="utf-8"?>
<shape xmlns:android="http://schemas.android.com/apk/res/android" android:shape="rectangle">
    <solid android:color="#38E3A018" />
    <corners android:radius="3.5dp" />
</shape>
`;

const WIDGET_TAG_P1_XML = `<?xml version="1.0" encoding="utf-8"?>
<shape xmlns:android="http://schemas.android.com/apk/res/android" android:shape="rectangle">
    <solid android:color="#384C8DFF" />
    <corners android:radius="3.5dp" />
</shape>
`;

const WIDGET_TAG_SPAN_XML = `<?xml version="1.0" encoding="utf-8"?>
<shape xmlns:android="http://schemas.android.com/apk/res/android" android:shape="rectangle">
    <solid android:color="#4D6366F1" />
    <corners android:radius="3.5dp" />
</shape>
`;

const WIDGET_ACCENT_CIRCLE_XML = `<?xml version="1.0" encoding="utf-8"?>
<shape xmlns:android="http://schemas.android.com/apk/res/android" android:shape="oval">
    <solid android:color="#4C8DFF" />
</shape>
`;

const WIDGET_OVERDUE_BADGE_XML = `<?xml version="1.0" encoding="utf-8"?>
<shape xmlns:android="http://schemas.android.com/apk/res/android" android:shape="rectangle">
    <solid android:color="#2EE5534B" />
    <corners android:radius="8dp" />
</shape>
`;

const WIDGET_HOST_PILL_DARK_XML = `<?xml version="1.0" encoding="utf-8"?>
<shape xmlns:android="http://schemas.android.com/apk/res/android" android:shape="rectangle">
    <solid android:color="#14FFFFFF" />
    <corners android:radius="5dp" />
</shape>
`;

const WIDGET_HOST_PILL_LIGHT_XML = `<?xml version="1.0" encoding="utf-8"?>
<shape xmlns:android="http://schemas.android.com/apk/res/android" android:shape="rectangle">
    <solid android:color="#12161B26" />
    <corners android:radius="5dp" />
</shape>
`;

const makeCheckboxDrawable = (strokeColor, fillColor = '#00000000') => `<?xml version="1.0" encoding="utf-8"?>
<shape xmlns:android="http://schemas.android.com/apk/res/android" android:shape="rectangle">
    <solid android:color="${fillColor}" />
    <corners android:radius="4.5dp" />
    <stroke android:width="1.7dp" android:color="${strokeColor}" />
    <size android:width="17dp" android:height="17dp" />
</shape>
`;

const makeChevronIcon = strokeColor => `<?xml version="1.0" encoding="utf-8"?>
<vector xmlns:android="http://schemas.android.com/apk/res/android"
    android:width="15dp"
    android:height="15dp"
    android:viewportWidth="16"
    android:viewportHeight="16">
    <path
        android:fillColor="#00000000"
        android:pathData="M4,6.2 L8,10.2 L12,6.2"
        android:strokeColor="${strokeColor}"
        android:strokeLineCap="round"
        android:strokeLineJoin="round"
        android:strokeWidth="1.8" />
</vector>
`;

const makePrevIcon = strokeColor => `<?xml version="1.0" encoding="utf-8"?>
<vector xmlns:android="http://schemas.android.com/apk/res/android"
    android:width="16dp"
    android:height="16dp"
    android:viewportWidth="24"
    android:viewportHeight="24">
    <path
        android:fillColor="#00000000"
        android:pathData="M15,18 L9,12 L15,6"
        android:strokeColor="${strokeColor}"
        android:strokeLineCap="round"
        android:strokeLineJoin="round"
        android:strokeWidth="2.1" />
</vector>
`;

const makeNextIcon = strokeColor => `<?xml version="1.0" encoding="utf-8"?>
<vector xmlns:android="http://schemas.android.com/apk/res/android"
    android:width="16dp"
    android:height="16dp"
    android:viewportWidth="24"
    android:viewportHeight="24">
    <path
        android:fillColor="#00000000"
        android:pathData="M9,18 L15,12 L9,6"
        android:strokeColor="${strokeColor}"
        android:strokeLineCap="round"
        android:strokeLineJoin="round"
        android:strokeWidth="2.1" />
</vector>
`;

const makeAddIcon = strokeColor => `<?xml version="1.0" encoding="utf-8"?>
<vector xmlns:android="http://schemas.android.com/apk/res/android"
    android:width="20dp"
    android:height="20dp"
    android:viewportWidth="24"
    android:viewportHeight="24">
    <path
        android:fillColor="#00000000"
        android:pathData="M12,5 L12,19 M5,12 L19,12"
        android:strokeColor="${strokeColor}"
        android:strokeLineCap="round"
        android:strokeWidth="2.2" />
</vector>
`;

const makeCalendarIcon = strokeColor => `<?xml version="1.0" encoding="utf-8"?>
<vector xmlns:android="http://schemas.android.com/apk/res/android"
    android:width="18dp"
    android:height="18dp"
    android:viewportWidth="24"
    android:viewportHeight="24">
    <path
        android:fillColor="#00000000"
        android:pathData="M5,4 L19,4 C20.1,4 21,4.9 21,6 L21,19 C21,20.1 20.1,21 19,21 L5,21 C3.9,21 3,20.1 3,19 L3,6 C3,4.9 3.9,4 5,4 Z M16,2 L16,6 M8,2 L8,6 M3,10 L21,10"
        android:strokeColor="${strokeColor}"
        android:strokeLineCap="round"
        android:strokeLineJoin="round"
        android:strokeWidth="1.9" />
</vector>
`;

const makeSettingsIcon = strokeColor => `<?xml version="1.0" encoding="utf-8"?>
<vector xmlns:android="http://schemas.android.com/apk/res/android"
    android:width="18dp"
    android:height="18dp"
    android:viewportWidth="24"
    android:viewportHeight="24">
    <path
        android:fillColor="#00000000"
        android:pathData="M12,15 A3,3 0 1,0 12,9 A3,3 0 1,0 12,15 Z"
        android:strokeColor="${strokeColor}"
        android:strokeWidth="1.9" />
    <path
        android:fillColor="#00000000"
        android:pathData="M19.4,15a1.65,1.65 0,0 0,0.33 1.82l0.06,0.06a2,2 0,1 1,-2.83 2.83l-0.06,-0.06a1.65,1.65 0,0 0,-1.82 -0.33 1.65,1.65 0,0 0,-1 1.51V21a2,2 0,1 1,-4 0v-0.09A1.65,1.65 0,0 0,9 19.4a1.65,1.65 0,0 0,-1.82 0.33l-0.06,0.06a2,2 0,1 1,-2.83 -2.83l0.06,-0.06a1.65,1.65 0,0 0,0.33 -1.82 1.65,1.65 0,0 0,-1.51 -1H3a2,2 0,1 1,0 -4h0.09A1.65,1.65 0,0 0,4.6 9a1.65,1.65 0,0 0,-0.33 -1.82l-0.06,-0.06a2,2 0,1 1,2.83 -2.83l0.06,0.06a1.65,1.65 0,0 0,1.82 0.33H9a1.65,1.65 0,0 0,1 -1.51V3a2,2 0,1 1,4 0v0.09a1.65,1.65 0,0 0,1 1.51 1.65,1.65 0,0 0,1.82 -0.33l0.06,-0.06a2,2 0,1 1,2.83 2.83l-0.06,0.06a1.65,1.65 0,0 0,-0.33 1.82V9a1.65,1.65 0,0 0,1.51 1H21a2,2 0,1 1,0 4h-0.09a1.65,1.65 0,0 0,-1.51 1z"
        android:strokeColor="${strokeColor}"
        android:strokeLineCap="round"
        android:strokeLineJoin="round"
        android:strokeWidth="1.75" />
</vector>
`;

const makeSearchIcon = strokeColor => `<?xml version="1.0" encoding="utf-8"?>
<vector xmlns:android="http://schemas.android.com/apk/res/android"
    android:width="18dp"
    android:height="18dp"
    android:viewportWidth="24"
    android:viewportHeight="24">
    <path
        android:fillColor="#00000000"
        android:pathData="M11,19 A8,8 0 1,0 11,3 A8,8 0 1,0 11,19 Z M21,21 L16.65,16.65"
        android:strokeColor="${strokeColor}"
        android:strokeLineCap="round"
        android:strokeLineJoin="round"
        android:strokeWidth="2.0" />
</vector>
`;

const makeRefreshIcon = strokeColor => `<?xml version="1.0" encoding="utf-8"?>
<vector xmlns:android="http://schemas.android.com/apk/res/android"
    android:width="18dp"
    android:height="18dp"
    android:viewportWidth="24"
    android:viewportHeight="24">
    <path
        android:fillColor="#00000000"
        android:pathData="M21,12 A9,9 0 1,1 18.36,5.64 L21,8 M21,3 L21,8 L16,8"
        android:strokeColor="${strokeColor}"
        android:strokeLineCap="round"
        android:strokeLineJoin="round"
        android:strokeWidth="2.1" />
</vector>
`;

const ICON_CHEVRON_XML = makeChevronIcon('#A8B3C7');
const ICON_CHEVRON_LIGHT_XML = makeChevronIcon('#475569');
const ICON_PREV_XML = makePrevIcon('#E2E8F0');
const ICON_PREV_LIGHT_XML = makePrevIcon('#1F2937');
const ICON_NEXT_XML = makeNextIcon('#E2E8F0');
const ICON_NEXT_LIGHT_XML = makeNextIcon('#1F2937');
const ICON_ADD_XML = makeAddIcon('#E2E8F0');
const ICON_ADD_LIGHT_XML = makeAddIcon('#1F2937');
const ICON_CALENDAR_XML = makeCalendarIcon('#E2E8F0');
const ICON_CALENDAR_LIGHT_XML = makeCalendarIcon('#1F2937');
const ICON_SETTINGS_XML = makeSettingsIcon('#E2E8F0');
const ICON_SETTINGS_LIGHT_XML = makeSettingsIcon('#1F2937');
const ICON_SEARCH_XML = makeSearchIcon('#E2E8F0');
const ICON_SEARCH_LIGHT_XML = makeSearchIcon('#1F2937');
const ICON_REFRESH_XML = makeRefreshIcon('#E2E8F0');
const ICON_REFRESH_LIGHT_XML = makeRefreshIcon('#1F2937');

const ICON_MORE_XML = `<?xml version="1.0" encoding="utf-8"?>
<vector xmlns:android="http://schemas.android.com/apk/res/android"
    android:width="20dp"
    android:height="20dp"
    android:viewportWidth="24"
    android:viewportHeight="24">
    <path
        android:fillColor="#E2E8F0"
        android:pathData="M12,5 m-1.6,0 a1.6,1.6 0 1,0 3.2,0 a1.6,1.6 0 1,0 -3.2,0" />
    <path
        android:fillColor="#E2E8F0"
        android:pathData="M12,12 m-1.6,0 a1.6,1.6 0 1,0 3.2,0 a1.6,1.6 0 1,0 -3.2,0" />
    <path
        android:fillColor="#E2E8F0"
        android:pathData="M12,19 m-1.6,0 a1.6,1.6 0 1,0 3.2,0 a1.6,1.6 0 1,0 -3.2,0" />
</vector>
`;

// ---------------------------------------------------------------------------
// AppWidget Provider Metadata XMLs (ALL with previewLayout + reconfigurable Settings!)
// ---------------------------------------------------------------------------

const WIDGET_LIST_INFO_XML = `<?xml version="1.0" encoding="utf-8"?>
<appwidget-provider xmlns:android="http://schemas.android.com/apk/res/android"
    android:configure="dev.starhelm.mobile.widget.StarHelmWidgetConfigActivity"
    android:description="@string/widget_starhelm_description"
    android:initialLayout="@layout/widget_starhelm"
    android:previewLayout="@layout/widget_starhelm_preview"
    android:minWidth="250dp"
    android:minHeight="180dp"
    android:minResizeWidth="180dp"
    android:minResizeHeight="120dp"
    android:targetCellWidth="4"
    android:targetCellHeight="3"
    android:resizeMode="horizontal|vertical"
    android:updatePeriodMillis="1800000"
    android:widgetCategory="home_screen"
    android:widgetFeatures="reconfigurable" />
`;

const WIDGET_CALENDAR_INFO_XML = `<?xml version="1.0" encoding="utf-8"?>
<appwidget-provider xmlns:android="http://schemas.android.com/apk/res/android"
    android:configure="dev.starhelm.mobile.widget.StarHelmWidgetConfigActivity"
    android:description="@string/widget_calendar_description"
    android:initialLayout="@layout/widget_starhelm_calendar"
    android:previewLayout="@layout/widget_calendar_preview"
    android:minWidth="250dp"
    android:minHeight="250dp"
    android:minResizeWidth="220dp"
    android:minResizeHeight="200dp"
    android:targetCellWidth="4"
    android:targetCellHeight="4"
    android:resizeMode="horizontal|vertical"
    android:updatePeriodMillis="1800000"
    android:widgetCategory="home_screen"
    android:widgetFeatures="reconfigurable" />
`;

const WIDGET_COMPACT_INFO_XML = `<?xml version="1.0" encoding="utf-8"?>
<appwidget-provider xmlns:android="http://schemas.android.com/apk/res/android"
    android:configure="dev.starhelm.mobile.widget.StarHelmWidgetConfigActivity"
    android:description="@string/widget_compact_description"
    android:initialLayout="@layout/widget_starhelm_compact"
    android:previewLayout="@layout/widget_compact_preview"
    android:minWidth="280dp"
    android:minHeight="110dp"
    android:minResizeWidth="220dp"
    android:minResizeHeight="100dp"
    android:targetCellWidth="4"
    android:targetCellHeight="2"
    android:resizeMode="horizontal|vertical"
    android:updatePeriodMillis="1800000"
    android:widgetCategory="home_screen"
    android:widgetFeatures="reconfigurable" />
`;

const WIDGET_QUICKADD_INFO_XML = `<?xml version="1.0" encoding="utf-8"?>
<appwidget-provider xmlns:android="http://schemas.android.com/apk/res/android"
    android:configure="dev.starhelm.mobile.widget.StarHelmWidgetConfigActivity"
    android:description="@string/widget_quickadd_description"
    android:initialLayout="@layout/widget_starhelm_quickadd"
    android:previewLayout="@layout/widget_quickadd_preview"
    android:minWidth="250dp"
    android:minHeight="48dp"
    android:minResizeWidth="180dp"
    android:minResizeHeight="44dp"
    android:targetCellWidth="4"
    android:targetCellHeight="1"
    android:resizeMode="horizontal"
    android:updatePeriodMillis="1800000"
    android:widgetCategory="home_screen"
    android:widgetFeatures="reconfigurable" />
`;

// ---------------------------------------------------------------------------
// Widget 1: 星舵待办清单 (4x3) Layout + Item + Picker Preview
// ---------------------------------------------------------------------------

const WIDGET_LAYOUT_XML = `<?xml version="1.0" encoding="utf-8"?>
<FrameLayout xmlns:android="http://schemas.android.com/apk/res/android"
    android:id="@+id/widget_root"
    android:layout_width="match_parent"
    android:layout_height="match_parent">

    <ImageView
        android:id="@+id/widget_bg_image"
        android:layout_width="match_parent"
        android:layout_height="match_parent"
        android:contentDescription=""
        android:scaleType="fitXY"
        android:src="@drawable/widget_bg_dark" />

    <LinearLayout
        android:layout_width="match_parent"
        android:layout_height="match_parent"
        android:orientation="vertical"
        android:paddingStart="14dp"
        android:paddingEnd="11dp"
        android:paddingTop="10dp"
        android:paddingBottom="6dp">

        <!-- Header: Time Scope Switcher + Calendar / Add / Settings -->
        <LinearLayout
            android:layout_width="match_parent"
            android:layout_height="34dp"
            android:gravity="center_vertical"
            android:orientation="horizontal">

            <LinearLayout
                android:id="@+id/widget_view_switcher"
                android:layout_width="wrap_content"
                android:layout_height="match_parent"
                android:gravity="center_vertical"
                android:orientation="horizontal"
                android:paddingEnd="8dp">

                <TextView
                    android:id="@+id/widget_view_title"
                    android:layout_width="wrap_content"
                    android:layout_height="wrap_content"
                    android:singleLine="true"
                    android:text="今天 · 0"
                    android:textColor="#F5F7FA"
                    android:textSize="17.5sp"
                    android:textStyle="bold" />

                <ImageView
                    android:id="@+id/widget_view_chevron"
                    android:layout_width="15dp"
                    android:layout_height="15dp"
                    android:layout_marginStart="5dp"
                    android:contentDescription="切换时间范围"
                    android:scaleType="centerInside"
                    android:src="@drawable/ic_widget_chevron" />
            </LinearLayout>

            <TextView
                android:id="@+id/widget_header_spacer"
                android:layout_width="0dp"
                android:layout_height="match_parent"
                android:layout_weight="1"
                android:text="" />

            <TextView
                android:id="@+id/widget_btn_postpone"
                android:layout_width="wrap_content"
                android:layout_height="24dp"
                android:layout_marginEnd="4dp"
                android:background="@drawable/widget_overdue_badge"
                android:gravity="center"
                android:paddingStart="7dp"
                android:paddingEnd="7dp"
                android:singleLine="true"
                android:text="顺延"
                android:textColor="#FF7B75"
                android:textSize="11sp"
                android:textStyle="bold"
                android:visibility="gone" />

            <ImageView
                android:id="@+id/widget_btn_search"
                android:layout_width="30dp"
                android:layout_height="32dp"
                android:contentDescription="快速搜索待办"
                android:padding="6dp"
                android:scaleType="centerInside"
                android:src="@drawable/ic_widget_search" />

            <ImageView
                android:id="@+id/widget_btn_calendar"
                android:layout_width="30dp"
                android:layout_height="32dp"
                android:contentDescription="打开悬浮月历"
                android:padding="6dp"
                android:scaleType="centerInside"
                android:src="@drawable/ic_widget_calendar" />

            <ImageView
                android:id="@+id/widget_btn_add"
                android:layout_width="30dp"
                android:layout_height="32dp"
                android:contentDescription="快速添加待办"
                android:padding="5dp"
                android:scaleType="centerInside"
                android:src="@drawable/ic_widget_add" />

            <ImageView
                android:id="@+id/widget_btn_settings"
                android:layout_width="28dp"
                android:layout_height="32dp"
                android:contentDescription="小组件设置"
                android:padding="5dp"
                android:scaleType="centerInside"
                android:src="@drawable/ic_widget_settings" />
        </LinearLayout>

        <!-- Orthogonal Status Filter Strip (Live Counts + Auto-Hide-Zero Pills!) -->
        <LinearLayout
            android:id="@+id/widget_status_strip"
            android:layout_width="match_parent"
            android:layout_height="wrap_content"
            android:layout_marginTop="6dp"
            android:layout_marginBottom="6dp"
            android:gravity="center_vertical"
            android:orientation="horizontal">

            <TextView
                android:id="@+id/widget_st_all"
                android:layout_width="0dp"
                android:layout_height="wrap_content"
                android:minHeight="32dp"
                android:layout_weight="1.05"
                android:layout_marginEnd="4dp"
                android:background="@drawable/widget_pill_active"
                android:gravity="center"
                android:paddingStart="3dp"
                android:paddingEnd="3dp"
                android:paddingTop="4dp"
                android:paddingBottom="4dp"
                android:singleLine="true"
                android:text="全部"
                android:textColor="#7BB4FF"
                android:textSize="13sp"
                android:textStyle="bold" />

            <TextView
                android:id="@+id/widget_st_inbox"
                android:layout_width="0dp"
                android:layout_height="wrap_content"
                android:minHeight="32dp"
                android:layout_weight="1.25"
                android:layout_marginEnd="4dp"
                android:background="@drawable/widget_pill_bg"
                android:gravity="center"
                android:paddingStart="3dp"
                android:paddingEnd="3dp"
                android:paddingTop="4dp"
                android:paddingBottom="4dp"
                android:singleLine="true"
                android:text="待派发"
                android:textColor="#C2CAD8"
                android:textSize="13sp" />

            <TextView
                android:id="@+id/widget_st_running"
                android:layout_width="0dp"
                android:layout_height="wrap_content"
                android:minHeight="32dp"
                android:layout_weight="1.25"
                android:layout_marginEnd="4dp"
                android:background="@drawable/widget_pill_bg"
                android:gravity="center"
                android:paddingStart="3dp"
                android:paddingEnd="3dp"
                android:paddingTop="4dp"
                android:paddingBottom="4dp"
                android:singleLine="true"
                android:text="执行中"
                android:textColor="#C2CAD8"
                android:textSize="13sp" />

            <TextView
                android:id="@+id/widget_st_review"
                android:layout_width="0dp"
                android:layout_height="wrap_content"
                android:minHeight="32dp"
                android:layout_weight="1.25"
                android:layout_marginEnd="4dp"
                android:background="@drawable/widget_pill_bg"
                android:gravity="center"
                android:paddingStart="3dp"
                android:paddingEnd="3dp"
                android:paddingTop="4dp"
                android:paddingBottom="4dp"
                android:singleLine="true"
                android:text="待验收"
                android:textColor="#C2CAD8"
                android:textSize="13sp" />

            <TextView
                android:id="@+id/widget_st_other"
                android:layout_width="0dp"
                android:layout_height="wrap_content"
                android:minHeight="32dp"
                android:layout_weight="1.05"
                android:layout_marginEnd="4dp"
                android:background="@drawable/widget_pill_bg"
                android:gravity="center"
                android:paddingStart="3dp"
                android:paddingEnd="3dp"
                android:paddingTop="4dp"
                android:paddingBottom="4dp"
                android:singleLine="true"
                android:text="其他"
                android:textColor="#C2CAD8"
                android:textSize="13sp" />

            <TextView
                android:id="@+id/widget_st_shelved"
                android:layout_width="0dp"
                android:layout_height="wrap_content"
                android:minHeight="32dp"
                android:layout_weight="1.25"
                android:background="@drawable/widget_pill_bg"
                android:gravity="center"
                android:paddingStart="3dp"
                android:paddingEnd="3dp"
                android:paddingTop="4dp"
                android:paddingBottom="4dp"
                android:singleLine="true"
                android:text="已搁置"
                android:textColor="#C2CAD8"
                android:textSize="13sp"
                android:visibility="gone" />
        </LinearLayout>

        <ListView
            android:id="@+id/widget_list"
            android:layout_width="match_parent"
            android:layout_height="0dp"
            android:layout_weight="1"
            android:divider="@null"
            android:dividerHeight="0dp"
            android:fadingEdgeLength="22dp"
            android:listSelector="@android:color/transparent"
            android:requiresFadingEdge="vertical"
            android:scrollbars="none" />

        <TextView
            android:id="@+id/widget_empty"
            android:layout_width="match_parent"
            android:layout_height="0dp"
            android:layout_weight="1"
            android:gravity="center"
            android:padding="12dp"
            android:text="暂无待办 · 点右上角 + 快速添加"
            android:textColor="#8E95A4"
            android:textSize="13sp"
            android:visibility="gone" />
    </LinearLayout>
</FrameLayout>
`;

const WIDGET_LIST_PREVIEW_XML = `<?xml version="1.0" encoding="utf-8"?>
<LinearLayout xmlns:android="http://schemas.android.com/apk/res/android"
    android:layout_width="match_parent"
    android:layout_height="match_parent"
    android:background="@drawable/widget_starhelm_bg"
    android:orientation="vertical"
    android:paddingStart="12dp"
    android:paddingEnd="10dp"
    android:paddingTop="10dp"
    android:paddingBottom="8dp">

    <LinearLayout
        android:layout_width="match_parent"
        android:layout_height="28dp"
        android:gravity="center_vertical"
        android:orientation="horizontal">
        <TextView
            android:layout_width="wrap_content"
            android:layout_height="wrap_content"
            android:singleLine="true"
            android:text="今天 · 5"
            android:textColor="#F5F7FA"
            android:textSize="15.5sp"
            android:textStyle="bold" />
        <ImageView
            android:layout_width="13dp"
            android:layout_height="13dp"
            android:layout_marginStart="4dp"
            android:src="@drawable/ic_widget_chevron" />
        <TextView android:layout_width="0dp" android:layout_height="1dp" android:layout_weight="1" android:text="" />
        <ImageView android:layout_width="16dp" android:layout_height="16dp" android:layout_marginEnd="9dp" android:src="@drawable/ic_widget_calendar" />
        <ImageView android:layout_width="17dp" android:layout_height="17dp" android:src="@drawable/ic_widget_add" />
    </LinearLayout>

    <LinearLayout
        android:layout_width="match_parent"
        android:layout_height="wrap_content"
        android:layout_marginTop="5dp"
        android:layout_marginBottom="6dp"
        android:orientation="horizontal">
        <TextView android:layout_width="0dp" android:layout_height="22dp" android:layout_weight="1" android:layout_marginEnd="4dp" android:background="@drawable/widget_pill_active" android:gravity="center" android:singleLine="true" android:text="全部" android:textColor="#7BB4FF" android:textSize="10.5sp" android:textStyle="bold" />
        <TextView android:layout_width="0dp" android:layout_height="22dp" android:layout_weight="1.3" android:layout_marginEnd="4dp" android:background="@drawable/widget_pill_bg" android:gravity="center" android:singleLine="true" android:text="待派发" android:textColor="#C2CAD8" android:textSize="10.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="22dp" android:layout_weight="1.3" android:layout_marginEnd="4dp" android:background="@drawable/widget_pill_bg" android:gravity="center" android:singleLine="true" android:text="执行中" android:textColor="#C2CAD8" android:textSize="10.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="22dp" android:layout_weight="1.3" android:background="@drawable/widget_pill_bg" android:gravity="center" android:singleLine="true" android:text="待验收" android:textColor="#C2CAD8" android:textSize="10.5sp" />
    </LinearLayout>

    <LinearLayout android:layout_width="match_parent" android:layout_height="31dp" android:gravity="center_vertical" android:orientation="horizontal">
        <ImageView android:layout_width="15dp" android:layout_height="15dp" android:layout_marginEnd="8dp" android:src="@drawable/widget_cb_p5" />
        <TextView android:layout_width="0dp" android:layout_height="wrap_content" android:layout_weight="1" android:ellipsize="end" android:singleLine="true" android:text="紧急排查截图中的异常" android:textColor="#F2F4F8" android:textSize="12.5sp" />
        <TextView android:layout_width="wrap_content" android:layout_height="wrap_content" android:layout_marginStart="6dp" android:singleLine="true" android:text="今天" android:textColor="#4C8DFF" android:textSize="11sp" />
    </LinearLayout>

    <LinearLayout android:layout_width="match_parent" android:layout_height="31dp" android:gravity="center_vertical" android:orientation="horizontal">
        <ImageView android:layout_width="15dp" android:layout_height="15dp" android:layout_marginEnd="8dp" android:src="@drawable/widget_cb_p3" />
        <TextView android:layout_width="0dp" android:layout_height="wrap_content" android:layout_weight="1" android:ellipsize="end" android:singleLine="true" android:text="撰写本周工作周报" android:textColor="#F2F4F8" android:textSize="12.5sp" />
        <TextView android:layout_width="wrap_content" android:layout_height="wrap_content" android:layout_marginStart="6dp" android:singleLine="true" android:text="18:00" android:textColor="#8C92A0" android:textSize="11sp" />
    </LinearLayout>

    <LinearLayout android:layout_width="match_parent" android:layout_height="31dp" android:gravity="center_vertical" android:orientation="horizontal">
        <ImageView android:layout_width="15dp" android:layout_height="15dp" android:layout_marginEnd="8dp" android:src="@drawable/widget_cb_p1" />
        <TextView android:layout_width="0dp" android:layout_height="wrap_content" android:layout_weight="1" android:ellipsize="end" android:singleLine="true" android:text="推进监控群告警配置" android:textColor="#F2F4F8" android:textSize="12.5sp" />
        <TextView android:layout_width="wrap_content" android:layout_height="wrap_content" android:layout_marginStart="6dp" android:singleLine="true" android:text="明天" android:textColor="#8C92A0" android:textSize="11sp" />
    </LinearLayout>

    <LinearLayout android:layout_width="match_parent" android:layout_height="31dp" android:gravity="center_vertical" android:orientation="horizontal">
        <ImageView android:layout_width="15dp" android:layout_height="15dp" android:layout_marginEnd="8dp" android:src="@drawable/widget_cb_p1" />
        <TextView android:layout_width="0dp" android:layout_height="wrap_content" android:layout_weight="1" android:ellipsize="end" android:singleLine="true" android:text="评审 1.4 接口压测报告" android:textColor="#F2F4F8" android:textSize="12.5sp" />
        <TextView android:layout_width="wrap_content" android:layout_height="wrap_content" android:layout_marginStart="6dp" android:singleLine="true" android:text="12-19" android:textColor="#8C92A0" android:textSize="11sp" />
    </LinearLayout>

    <LinearLayout android:layout_width="match_parent" android:layout_height="31dp" android:gravity="center_vertical" android:orientation="horizontal">
        <ImageView android:layout_width="15dp" android:layout_height="15dp" android:layout_marginEnd="8dp" android:src="@drawable/widget_cb_p0" />
        <TextView android:layout_width="0dp" android:layout_height="wrap_content" android:layout_weight="1" android:ellipsize="end" android:singleLine="true" android:text="整理云侧技术债清单" android:textColor="#F2F4F8" android:textSize="12.5sp" />
        <TextView android:layout_width="wrap_content" android:layout_height="wrap_content" android:layout_marginStart="6dp" android:singleLine="true" android:text="12-20" android:textColor="#8C92A0" android:textSize="11sp" />
    </LinearLayout>
</LinearLayout>
`;

const WIDGET_ITEM_XML = `<?xml version="1.0" encoding="utf-8"?>
<LinearLayout xmlns:android="http://schemas.android.com/apk/res/android"
    android:id="@+id/widget_item_root"
    android:layout_width="match_parent"
    android:layout_height="wrap_content"
    android:minHeight="46dp"
    android:gravity="center_vertical"
    android:orientation="horizontal"
    android:paddingStart="0dp"
    android:paddingEnd="2dp"
    android:paddingTop="8dp"
    android:paddingBottom="8dp">

    <ImageView
        android:id="@+id/widget_item_cb"
        android:layout_width="34dp"
        android:layout_height="34dp"
        android:contentDescription="完成待办"
        android:paddingStart="0dp"
        android:paddingEnd="14dp"
        android:paddingTop="7dp"
        android:paddingBottom="7dp"
        android:scaleType="centerInside"
        android:src="@drawable/widget_cb_p0" />

    <TextView
        android:id="@+id/widget_item_title"
        android:layout_width="0dp"
        android:layout_height="wrap_content"
        android:layout_marginEnd="10dp"
        android:layout_weight="1"
        android:ellipsize="end"
        android:maxLines="1"
        android:textColor="#F2F4F8"
        android:textSize="16sp" />

    <TextView
        android:id="@+id/widget_item_host"
        android:layout_width="wrap_content"
        android:layout_height="wrap_content"
        android:layout_marginEnd="6dp"
        android:background="@drawable/widget_host_pill_dark"
        android:ellipsize="end"
        android:maxLines="1"
        android:paddingStart="6dp"
        android:paddingEnd="6dp"
        android:paddingTop="1.5dp"
        android:paddingBottom="1.5dp"
        android:singleLine="true"
        android:textColor="#9CA3AF"
        android:textSize="10.5sp"
        android:visibility="gone" />

    <TextView
        android:id="@+id/widget_item_due"
        android:layout_width="wrap_content"
        android:layout_height="wrap_content"
        android:fontFeatureSettings="tnum"
        android:gravity="end"
        android:singleLine="true"
        android:textColor="#8C92A0"
        android:textSize="12.5sp" />
</LinearLayout>
`;

const WIDGET_SECTION_XML = `<?xml version="1.0" encoding="utf-8"?>
<LinearLayout xmlns:android="http://schemas.android.com/apk/res/android"
    android:id="@+id/widget_section_root"
    android:layout_width="match_parent"
    android:layout_height="wrap_content"
    android:gravity="center_vertical"
    android:orientation="horizontal"
    android:paddingStart="2dp"
    android:paddingEnd="2dp"
    android:paddingTop="6dp"
    android:paddingBottom="2dp">

    <TextView
        android:id="@+id/widget_section_title"
        android:layout_width="match_parent"
        android:layout_height="wrap_content"
        android:singleLine="true"
        android:text="今天"
        android:textColor="#8E95A4"
        android:textSize="11.5sp"
        android:textStyle="bold" />
</LinearLayout>
`;

// ---------------------------------------------------------------------------
// Widget 2: 星舵月历视图 (4x4) — Full TickTick-Aligned Monthly Calendar Widget!
// ---------------------------------------------------------------------------

function buildCalendarGridRowsXml() {
  const rows = [];
  for (let r = 0; r < 6; r++) {
    const cells = [];
    for (let c = 0; c < 7; c++) {
      const idx = r * 7 + c;
      cells.push(`
        <LinearLayout
            android:id="@+id/cal_cell_${idx}"
            android:layout_width="0dp"
            android:layout_height="wrap_content"
            android:minHeight="46dp"
            android:layout_weight="1"
            android:layout_margin="1.5dp"
            android:background="@drawable/widget_cal_cell_normal"
            android:gravity="center_horizontal|top"
            android:orientation="vertical"
            android:paddingTop="3dp"
            android:paddingBottom="3dp"
            android:paddingStart="1dp"
            android:paddingEnd="1dp">

            <TextView
                android:id="@+id/cal_day_${idx}"
                android:layout_width="24dp"
                android:layout_height="22dp"
                android:gravity="center"
                android:singleLine="true"
                android:text=""
                android:textColor="#ECEFF5"
                android:textSize="13.5sp"
                android:textStyle="bold" />

            <TextView
                android:id="@+id/cal_lunar_${idx}"
                android:layout_width="match_parent"
                android:layout_height="wrap_content"
                android:ellipsize="end"
                android:gravity="center"
                android:singleLine="true"
                android:text=""
                android:textColor="#858E9E"
                android:textSize="9sp" />

            <TextView
                android:id="@+id/cal_tag_${idx}"
                android:layout_width="match_parent"
                android:layout_height="wrap_content"
                android:minHeight="14dp"
                android:layout_marginTop="1dp"
                android:ellipsize="end"
                android:gravity="center"
                android:paddingStart="2dp"
                android:paddingEnd="2dp"
                android:singleLine="true"
                android:text=""
                android:textColor="#F4F6FA"
                android:textSize="10sp"
                android:visibility="invisible" />
        </LinearLayout>`);
    }
    rows.push(`
    <LinearLayout
        android:id="@+id/cal_row_${r}"
        android:layout_width="match_parent"
        android:layout_height="wrap_content"
        android:orientation="horizontal">${cells.join('')}
    </LinearLayout>`);
  }
  return rows.join('\n');
}

const WIDGET_CALENDAR_LAYOUT_XML = `<?xml version="1.0" encoding="utf-8"?>
<FrameLayout xmlns:android="http://schemas.android.com/apk/res/android"
    android:id="@+id/cal_widget_root"
    android:layout_width="match_parent"
    android:layout_height="match_parent">

    <ImageView
        android:id="@+id/widget_bg_image"
        android:layout_width="match_parent"
        android:layout_height="match_parent"
        android:contentDescription=""
        android:scaleType="fitXY"
        android:src="@drawable/widget_bg_dark" />

    <LinearLayout
        android:layout_width="match_parent"
        android:layout_height="match_parent"
        android:orientation="vertical"
        android:paddingStart="12dp"
        android:paddingEnd="12dp"
        android:paddingTop="10dp"
        android:paddingBottom="8dp">

        <!-- Calendar Header: Month Title + < 今 > + Quick Add + Settings -->
        <LinearLayout
            android:layout_width="match_parent"
            android:layout_height="32dp"
            android:gravity="center_vertical"
            android:orientation="horizontal">

            <TextView
                android:id="@+id/cal_month_title"
                android:layout_width="wrap_content"
                android:layout_height="match_parent"
                android:gravity="center_vertical"
                android:paddingEnd="6dp"
                android:singleLine="true"
                android:text="2026年12月"
                android:textColor="#F5F7FA"
                android:textSize="16sp"
                android:textStyle="bold" />

            <TextView android:layout_width="0dp" android:layout_height="1dp" android:layout_weight="1" android:text="" />

            <TextView
                android:id="@+id/cal_btn_week_toggle"
                android:layout_width="wrap_content"
                android:layout_height="26dp"
                android:layout_marginEnd="4dp"
                android:background="@drawable/widget_pill_bg"
                android:gravity="center"
                android:paddingStart="7dp"
                android:paddingEnd="7dp"
                android:singleLine="true"
                android:text="周"
                android:textColor="#7BB4FF"
                android:textSize="11sp"
                android:textStyle="bold" />

            <LinearLayout
                android:id="@+id/cal_nav_pill"
                android:layout_width="wrap_content"
                android:layout_height="26dp"
                android:layout_marginEnd="5dp"
                android:background="@drawable/widget_pill_bg"
                android:gravity="center_vertical"
                android:orientation="horizontal"
                android:paddingStart="2dp"
                android:paddingEnd="2dp">

                <ImageView
                    android:id="@+id/cal_btn_prev"
                    android:layout_width="24dp"
                    android:layout_height="24dp"
                    android:contentDescription="上个月"
                    android:padding="4dp"
                    android:scaleType="centerInside"
                    android:src="@drawable/ic_widget_prev" />

                <TextView
                    android:id="@+id/cal_btn_today"
                    android:layout_width="wrap_content"
                    android:layout_height="24dp"
                    android:gravity="center"
                    android:paddingStart="6dp"
                    android:paddingEnd="6dp"
                    android:text="今"
                    android:textColor="#7BB4FF"
                    android:textSize="11.5sp"
                    android:textStyle="bold" />

                <ImageView
                    android:id="@+id/cal_btn_next"
                    android:layout_width="24dp"
                    android:layout_height="24dp"
                    android:contentDescription="下个月"
                    android:padding="4dp"
                    android:scaleType="centerInside"
                    android:src="@drawable/ic_widget_next" />
            </LinearLayout>

            <ImageView
                android:id="@+id/cal_btn_refresh"
                android:layout_width="24dp"
                android:layout_height="24dp"
                android:layout_marginEnd="4dp"
                android:background="@drawable/widget_pill_bg"
                android:contentDescription="刷新日程"
                android:padding="4dp"
                android:scaleType="centerInside"
                android:src="@drawable/ic_widget_refresh" />

            <ImageView
                android:id="@+id/cal_btn_add"
                android:layout_width="26dp"
                android:layout_height="26dp"
                android:layout_marginEnd="4dp"
                android:background="@drawable/widget_pill_active"
                android:contentDescription="添加到选中日期"
                android:padding="5dp"
                android:scaleType="centerInside"
                android:src="@drawable/ic_widget_add" />

            <ImageView
                android:id="@+id/cal_btn_settings"
                android:layout_width="26dp"
                android:layout_height="26dp"
                android:contentDescription="小组件设置"
                android:padding="4dp"
                android:scaleType="centerInside"
                android:src="@drawable/ic_widget_settings" />
        </LinearLayout>

        <!-- Mon - Sun Weekday Strip (Unified Secondary Typography Tier) -->
        <LinearLayout
            android:layout_width="match_parent"
            android:layout_height="22dp"
            android:layout_marginTop="4dp"
            android:gravity="center_vertical"
            android:orientation="horizontal">
            <TextView android:id="@+id/cal_wk_0" android:layout_width="0dp" android:layout_height="wrap_content" android:layout_weight="1" android:gravity="center" android:text="一" android:textColor="#9AA4B7" android:textSize="12.5sp" />
            <TextView android:id="@+id/cal_wk_1" android:layout_width="0dp" android:layout_height="wrap_content" android:layout_weight="1" android:gravity="center" android:text="二" android:textColor="#9AA4B7" android:textSize="12.5sp" />
            <TextView android:id="@+id/cal_wk_2" android:layout_width="0dp" android:layout_height="wrap_content" android:layout_weight="1" android:gravity="center" android:text="三" android:textColor="#9AA4B7" android:textSize="12.5sp" />
            <TextView android:id="@+id/cal_wk_3" android:layout_width="0dp" android:layout_height="wrap_content" android:layout_weight="1" android:gravity="center" android:text="四" android:textColor="#9AA4B7" android:textSize="12.5sp" />
            <TextView android:id="@+id/cal_wk_4" android:layout_width="0dp" android:layout_height="wrap_content" android:layout_weight="1" android:gravity="center" android:text="五" android:textColor="#9AA4B7" android:textSize="12.5sp" />
            <TextView android:id="@+id/cal_wk_5" android:layout_width="0dp" android:layout_height="wrap_content" android:layout_weight="1" android:gravity="center" android:text="六" android:textColor="#8891A3" android:textSize="12.5sp" />
            <TextView android:id="@+id/cal_wk_6" android:layout_width="0dp" android:layout_height="wrap_content" android:layout_weight="1" android:gravity="center" android:text="日" android:textColor="#8891A3" android:textSize="12.5sp" />
        </LinearLayout>

        <!-- 7x6 Interactive Calendar Grid (Row 6 auto-hidden on 5-row months) -->
        ${buildCalendarGridRowsXml()}

        <!-- Selected Day Agenda Strip (Harmonious Tier-2 Typography!) -->
        <LinearLayout
            android:layout_width="match_parent"
            android:layout_height="wrap_content"
            android:layout_marginTop="8dp"
            android:layout_marginBottom="4dp"
            android:gravity="center_vertical"
            android:orientation="horizontal">

            <TextView
                android:id="@+id/cal_agenda_title"
                android:layout_width="0dp"
                android:layout_height="wrap_content"
                android:layout_weight="1"
                android:singleLine="true"
                android:text="12月17日 周四 · 今天"
                android:textColor="#E2E8F0"
                android:textSize="14.5sp"
                android:textStyle="bold" />

            <TextView
                android:id="@+id/cal_agenda_add"
                android:layout_width="wrap_content"
                android:layout_height="wrap_content"
                android:text="+ 添加到当日"
                android:textColor="#7BB4FF"
                android:textSize="14sp"
                android:textStyle="bold" />
        </LinearLayout>

        <ListView
            android:id="@+id/cal_agenda_list"
            android:layout_width="match_parent"
            android:layout_height="0dp"
            android:layout_weight="1"
            android:divider="@null"
            android:dividerHeight="0dp"
            android:fadingEdgeLength="14dp"
            android:listSelector="@android:color/transparent"
            android:requiresFadingEdge="vertical"
            android:scrollbars="none" />

        <TextView
            android:id="@+id/cal_agenda_empty"
            android:layout_width="match_parent"
            android:layout_height="0dp"
            android:layout_weight="1"
            android:gravity="center"
            android:text="当日暂无待办 · 点右上角 + 添加"
            android:textColor="#7D8698"
            android:textSize="11.5sp"
            android:visibility="gone" />
    </LinearLayout>
</FrameLayout>
`;

const WIDGET_CALENDAR_PREVIEW_XML = `<?xml version="1.0" encoding="utf-8"?>
<LinearLayout xmlns:android="http://schemas.android.com/apk/res/android"
    android:layout_width="match_parent"
    android:layout_height="match_parent"
    android:background="@drawable/widget_starhelm_bg"
    android:orientation="vertical"
    android:paddingStart="11dp"
    android:paddingEnd="11dp"
    android:paddingTop="10dp"
    android:paddingBottom="8dp">

    <LinearLayout android:layout_width="match_parent" android:layout_height="26dp" android:gravity="center_vertical" android:orientation="horizontal">
        <TextView android:layout_width="wrap_content" android:layout_height="wrap_content" android:singleLine="true" android:text="2026年12月" android:textColor="#F5F7FA" android:textSize="14.5sp" android:textStyle="bold" />
        <TextView android:layout_width="0dp" android:layout_height="1dp" android:layout_weight="1" android:text="" />
        <TextView android:layout_width="wrap_content" android:layout_height="20dp" android:layout_marginEnd="5dp" android:background="@drawable/widget_pill_bg" android:gravity="center" android:paddingStart="7dp" android:paddingEnd="7dp" android:singleLine="true" android:text="&lt;  今  &gt;" android:textColor="#7BB4FF" android:textSize="10sp" android:textStyle="bold" />
        <ImageView android:layout_width="21dp" android:layout_height="21dp" android:background="@drawable/widget_pill_active" android:padding="4dp" android:src="@drawable/ic_widget_add" />
    </LinearLayout>

    <LinearLayout android:layout_width="match_parent" android:layout_height="16dp" android:layout_marginTop="4dp" android:orientation="horizontal">
        <TextView android:layout_width="0dp" android:layout_height="wrap_content" android:layout_weight="1" android:gravity="center" android:text="一" android:textColor="#8891A3" android:textSize="9.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="wrap_content" android:layout_weight="1" android:gravity="center" android:text="二" android:textColor="#8891A3" android:textSize="9.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="wrap_content" android:layout_weight="1" android:gravity="center" android:text="三" android:textColor="#8891A3" android:textSize="9.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="wrap_content" android:layout_weight="1" android:gravity="center" android:text="四" android:textColor="#8891A3" android:textSize="9.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="wrap_content" android:layout_weight="1" android:gravity="center" android:text="五" android:textColor="#8891A3" android:textSize="9.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="wrap_content" android:layout_weight="1" android:gravity="center" android:text="六" android:textColor="#8891A3" android:textSize="9.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="wrap_content" android:layout_weight="1" android:gravity="center" android:text="日" android:textColor="#8891A3" android:textSize="9.5sp" />
    </LinearLayout>

    <!-- Full 5-week Dec 2026 grid with uniform cell baseline -->
    <LinearLayout android:layout_width="match_parent" android:layout_height="24dp" android:layout_marginTop="2dp" android:gravity="center_vertical" android:orientation="horizontal">
        <TextView android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center" android:text="30" android:textColor="#565E70" android:textSize="10.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center" android:text="1" android:textColor="#C4CBD8" android:textSize="10.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center" android:text="2" android:textColor="#C4CBD8" android:textSize="10.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center" android:text="3" android:textColor="#C4CBD8" android:textSize="10.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center" android:text="4" android:textColor="#C4CBD8" android:textSize="10.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center" android:text="5" android:textColor="#C4CBD8" android:textSize="10.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center" android:text="6" android:textColor="#C4CBD8" android:textSize="10.5sp" />
    </LinearLayout>

    <LinearLayout android:layout_width="match_parent" android:layout_height="24dp" android:gravity="center_vertical" android:orientation="horizontal">
        <TextView android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center" android:text="7" android:textColor="#C4CBD8" android:textSize="10.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center" android:text="8" android:textColor="#C4CBD8" android:textSize="10.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center" android:text="9" android:textColor="#C4CBD8" android:textSize="10.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center" android:text="10" android:textColor="#C4CBD8" android:textSize="10.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center" android:text="11" android:textColor="#C4CBD8" android:textSize="10.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center" android:text="12" android:textColor="#C4CBD8" android:textSize="10.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center" android:text="13" android:textColor="#C4CBD8" android:textSize="10.5sp" />
    </LinearLayout>

    <LinearLayout android:layout_width="match_parent" android:layout_height="31dp" android:gravity="top" android:orientation="horizontal">
        <LinearLayout android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center_horizontal|top" android:orientation="vertical" android:paddingTop="2dp"><TextView android:layout_width="17dp" android:layout_height="17dp" android:gravity="center" android:text="14" android:textColor="#C4CBD8" android:textSize="10.5sp" /></LinearLayout>
        <LinearLayout android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center_horizontal|top" android:orientation="vertical" android:paddingTop="2dp"><TextView android:layout_width="17dp" android:layout_height="17dp" android:gravity="center" android:text="15" android:textColor="#C4CBD8" android:textSize="10.5sp" /></LinearLayout>
        <LinearLayout android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center_horizontal|top" android:orientation="vertical" android:paddingTop="2dp"><TextView android:layout_width="17dp" android:layout_height="17dp" android:gravity="center" android:text="16" android:textColor="#C4CBD8" android:textSize="10.5sp" /></LinearLayout>
        <LinearLayout android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:background="@drawable/widget_cal_cell_selected" android:gravity="center_horizontal|top" android:orientation="vertical" android:paddingTop="2dp" android:paddingStart="1dp" android:paddingEnd="1dp">
            <TextView android:layout_width="17dp" android:layout_height="17dp" android:background="@drawable/widget_today_circle" android:gravity="center" android:text="17" android:textColor="#FFFFFF" android:textSize="10sp" android:textStyle="bold" />
            <TextView android:layout_width="match_parent" android:layout_height="10dp" android:layout_marginTop="1dp" android:background="@drawable/widget_tag_p5" android:gravity="center" android:singleLine="true" android:text="3项" android:textColor="#FFD5D2" android:textSize="7.5sp" />
        </LinearLayout>
        <LinearLayout android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center_horizontal|top" android:orientation="vertical" android:paddingTop="2dp" android:paddingStart="1dp" android:paddingEnd="1dp">
            <TextView android:layout_width="17dp" android:layout_height="17dp" android:gravity="center" android:text="18" android:textColor="#C4CBD8" android:textSize="10.5sp" />
            <TextView android:layout_width="match_parent" android:layout_height="10dp" android:layout_marginTop="1dp" android:background="@drawable/widget_tag_p3" android:gravity="center" android:singleLine="true" android:text="周报" android:textColor="#FFF0C2" android:textSize="7.5sp" />
        </LinearLayout>
        <LinearLayout android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center_horizontal|top" android:orientation="vertical" android:paddingTop="2dp"><TextView android:layout_width="17dp" android:layout_height="17dp" android:gravity="center" android:text="19" android:textColor="#C4CBD8" android:textSize="10.5sp" /></LinearLayout>
        <LinearLayout android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center_horizontal|top" android:orientation="vertical" android:paddingTop="2dp"><TextView android:layout_width="17dp" android:layout_height="17dp" android:gravity="center" android:text="20" android:textColor="#C4CBD8" android:textSize="10.5sp" /></LinearLayout>
    </LinearLayout>

    <LinearLayout android:layout_width="match_parent" android:layout_height="24dp" android:gravity="center_vertical" android:orientation="horizontal">
        <TextView android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center" android:text="21" android:textColor="#C4CBD8" android:textSize="10.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center" android:text="22" android:textColor="#C4CBD8" android:textSize="10.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center" android:text="23" android:textColor="#C4CBD8" android:textSize="10.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center" android:text="24" android:textColor="#C4CBD8" android:textSize="10.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center" android:text="25" android:textColor="#C4CBD8" android:textSize="10.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center" android:text="26" android:textColor="#C4CBD8" android:textSize="10.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center" android:text="27" android:textColor="#C4CBD8" android:textSize="10.5sp" />
    </LinearLayout>

    <LinearLayout android:layout_width="match_parent" android:layout_height="24dp" android:gravity="center_vertical" android:orientation="horizontal">
        <TextView android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center" android:text="28" android:textColor="#C4CBD8" android:textSize="10.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center" android:text="29" android:textColor="#C4CBD8" android:textSize="10.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center" android:text="30" android:textColor="#C4CBD8" android:textSize="10.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center" android:text="31" android:textColor="#C4CBD8" android:textSize="10.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center" android:text="1" android:textColor="#565E70" android:textSize="10.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center" android:text="2" android:textColor="#565E70" android:textSize="10.5sp" />
        <TextView android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center" android:text="3" android:textColor="#565E70" android:textSize="10.5sp" />
    </LinearLayout>

    <LinearLayout android:layout_width="match_parent" android:layout_height="wrap_content" android:layout_marginTop="5dp" android:orientation="horizontal">
        <TextView android:layout_width="0dp" android:layout_height="wrap_content" android:layout_weight="1" android:singleLine="true" android:text="12月17日 周四 · 今天 (3)" android:textColor="#CFD6E4" android:textSize="10.5sp" android:textStyle="bold" />
        <TextView android:layout_width="wrap_content" android:layout_height="wrap_content" android:singleLine="true" android:text="+ 添加" android:textColor="#7BB4FF" android:textSize="10.5sp" android:textStyle="bold" />
    </LinearLayout>

    <LinearLayout android:layout_width="match_parent" android:layout_height="26dp" android:layout_marginTop="2dp" android:gravity="center_vertical" android:orientation="horizontal">
        <ImageView android:layout_width="13dp" android:layout_height="13dp" android:layout_marginEnd="7dp" android:src="@drawable/widget_cb_p5" />
        <TextView android:layout_width="0dp" android:layout_height="wrap_content" android:layout_weight="1" android:ellipsize="end" android:singleLine="true" android:text="紧急排查截图中的异常" android:textColor="#F2F4F8" android:textSize="12sp" />
        <TextView android:layout_width="wrap_content" android:layout_height="wrap_content" android:layout_marginStart="5dp" android:singleLine="true" android:text="今天" android:textColor="#4C8DFF" android:textSize="10.5sp" />
    </LinearLayout>

    <LinearLayout android:layout_width="match_parent" android:layout_height="26dp" android:gravity="center_vertical" android:orientation="horizontal">
        <ImageView android:layout_width="13dp" android:layout_height="13dp" android:layout_marginEnd="7dp" android:src="@drawable/widget_cb_p3" />
        <TextView android:layout_width="0dp" android:layout_height="wrap_content" android:layout_weight="1" android:ellipsize="end" android:singleLine="true" android:text="撰写本周工作周报" android:textColor="#F2F4F8" android:textSize="12sp" />
        <TextView android:layout_width="wrap_content" android:layout_height="wrap_content" android:layout_marginStart="5dp" android:singleLine="true" android:text="18:00" android:textColor="#8C92A0" android:textSize="10.5sp" />
    </LinearLayout>

    <LinearLayout android:layout_width="match_parent" android:layout_height="26dp" android:gravity="center_vertical" android:orientation="horizontal">
        <ImageView android:layout_width="13dp" android:layout_height="13dp" android:layout_marginEnd="7dp" android:src="@drawable/widget_cb_p1" />
        <TextView android:layout_width="0dp" android:layout_height="wrap_content" android:layout_weight="1" android:ellipsize="end" android:singleLine="true" android:text="推进监控群告警配置" android:textColor="#F2F4F8" android:textSize="12sp" />
        <TextView android:layout_width="wrap_content" android:layout_height="wrap_content" android:layout_marginStart="5dp" android:singleLine="true" android:text="20:00" android:textColor="#8C92A0" android:textSize="10.5sp" />
    </LinearLayout>
</LinearLayout>
`;

// ---------------------------------------------------------------------------
// Widget 3: 星舵今日速览 (4x2 Compact Split Card) + Picker Preview
// ---------------------------------------------------------------------------

const WIDGET_COMPACT_LAYOUT_XML = `<?xml version="1.0" encoding="utf-8"?>
<FrameLayout xmlns:android="http://schemas.android.com/apk/res/android"
    android:id="@+id/compact_root"
    android:layout_width="match_parent"
    android:layout_height="match_parent">

    <ImageView
        android:id="@+id/widget_bg_image"
        android:layout_width="match_parent"
        android:layout_height="match_parent"
        android:contentDescription=""
        android:scaleType="fitXY"
        android:src="@drawable/widget_bg_dark" />

    <LinearLayout
        android:layout_width="match_parent"
        android:layout_height="match_parent"
        android:orientation="horizontal"
        android:paddingStart="14dp"
        android:paddingEnd="12dp"
        android:paddingTop="12dp"
        android:paddingBottom="12dp">

        <!-- Left Date + Lunar + Stats Column -->
        <LinearLayout
            android:id="@+id/compact_date_col"
            android:layout_width="96dp"
            android:layout_height="match_parent"
            android:layout_marginEnd="10dp"
            android:gravity="center_vertical"
            android:orientation="vertical">

            <TextView
                android:id="@+id/compact_month_wk"
                android:layout_width="wrap_content"
                android:layout_height="wrap_content"
                android:singleLine="true"
                android:text="12月 · 周四"
                android:textColor="#8EA8D8"
                android:textSize="11.5sp"
                android:textStyle="bold" />

            <TextView
                android:id="@+id/compact_lunar_tv"
                android:layout_width="wrap_content"
                android:layout_height="wrap_content"
                android:singleLine="true"
                android:text="农历初一"
                android:textColor="#9AA4B7"
                android:textSize="10sp" />

            <TextView
                android:id="@+id/compact_day_num"
                android:layout_width="wrap_content"
                android:layout_height="wrap_content"
                android:text="17"
                android:textColor="#F5F7FA"
                android:textSize="32sp"
                android:textStyle="bold" />

            <TextView
                android:id="@+id/compact_today_cnt"
                android:layout_width="wrap_content"
                android:layout_height="wrap_content"
                android:text="今日 0 项"
                android:textColor="#A7B0C0"
                android:textSize="11sp" />

            <TextView
                android:id="@+id/compact_overdue_pill"
                android:layout_width="wrap_content"
                android:layout_height="wrap_content"
                android:layout_marginTop="4dp"
                android:background="@drawable/widget_overdue_badge"
                android:paddingStart="6dp"
                android:paddingEnd="6dp"
                android:paddingTop="2dp"
                android:paddingBottom="2dp"
                android:text="1 项逾期"
                android:textColor="#FF7B75"
                android:textSize="10sp"
                android:textStyle="bold"
                android:visibility="gone" />
        </LinearLayout>

        <!-- Right Top 3 Interactive Tasks -->
        <LinearLayout
            android:layout_width="0dp"
            android:layout_height="match_parent"
            android:layout_weight="1"
            android:orientation="vertical">

            <LinearLayout
                android:layout_width="match_parent"
                android:layout_height="24dp"
                android:gravity="center_vertical"
                android:orientation="horizontal">

                <TextView
                    android:id="@+id/compact_right_title"
                    android:layout_width="0dp"
                    android:layout_height="wrap_content"
                    android:layout_weight="1"
                    android:text="今日待办"
                    android:textColor="#9AA4B7"
                    android:textSize="11.5sp"
                    android:textStyle="bold" />

                <ImageView
                    android:id="@+id/compact_btn_settings"
                    android:layout_width="24dp"
                    android:layout_height="24dp"
                    android:layout_marginEnd="4dp"
                    android:contentDescription="小组件设置"
                    android:padding="4dp"
                    android:scaleType="centerInside"
                    android:src="@drawable/ic_widget_settings" />

                <ImageView
                    android:id="@+id/compact_btn_add"
                    android:layout_width="24dp"
                    android:layout_height="24dp"
                    android:background="@drawable/widget_pill_active"
                    android:contentDescription="快速添加"
                    android:padding="4dp"
                    android:scaleType="centerInside"
                    android:src="@drawable/ic_widget_add" />
            </LinearLayout>

            <LinearLayout
                android:id="@+id/compact_row_0"
                android:layout_width="match_parent"
                android:layout_height="28dp"
                android:gravity="center_vertical"
                android:orientation="horizontal"
                android:visibility="gone">
                <ImageView android:id="@+id/compact_cb_0" android:layout_width="24dp" android:layout_height="28dp" android:paddingEnd="8dp" android:paddingTop="6dp" android:paddingBottom="6dp" android:scaleType="centerInside" android:src="@drawable/widget_cb_p0" />
                <TextView android:id="@+id/compact_title_0" android:layout_width="0dp" android:layout_height="wrap_content" android:layout_weight="1" android:ellipsize="end" android:maxLines="1" android:textColor="#F2F4F8" android:textSize="13sp" />
            </LinearLayout>

            <LinearLayout
                android:id="@+id/compact_row_1"
                android:layout_width="match_parent"
                android:layout_height="28dp"
                android:gravity="center_vertical"
                android:orientation="horizontal"
                android:visibility="gone">
                <ImageView android:id="@+id/compact_cb_1" android:layout_width="24dp" android:layout_height="28dp" android:paddingEnd="8dp" android:paddingTop="6dp" android:paddingBottom="6dp" android:scaleType="centerInside" android:src="@drawable/widget_cb_p0" />
                <TextView android:id="@+id/compact_title_1" android:layout_width="0dp" android:layout_height="wrap_content" android:layout_weight="1" android:ellipsize="end" android:maxLines="1" android:textColor="#F2F4F8" android:textSize="13sp" />
            </LinearLayout>

            <LinearLayout
                android:id="@+id/compact_row_2"
                android:layout_width="match_parent"
                android:layout_height="28dp"
                android:gravity="center_vertical"
                android:orientation="horizontal"
                android:visibility="gone">
                <ImageView android:id="@+id/compact_cb_2" android:layout_width="24dp" android:layout_height="28dp" android:paddingEnd="8dp" android:paddingTop="6dp" android:paddingBottom="6dp" android:scaleType="centerInside" android:src="@drawable/widget_cb_p0" />
                <TextView android:id="@+id/compact_title_2" android:layout_width="0dp" android:layout_height="wrap_content" android:layout_weight="1" android:ellipsize="end" android:maxLines="1" android:textColor="#F2F4F8" android:textSize="13sp" />
            </LinearLayout>

            <TextView
                android:id="@+id/compact_empty"
                android:layout_width="match_parent"
                android:layout_height="0dp"
                android:layout_weight="1"
                android:gravity="center_vertical"
                android:text="今日待办已全部完成 ✨"
                android:textColor="#8E95A4"
                android:textSize="12.5sp"
                android:visibility="gone" />
        </LinearLayout>
    </LinearLayout>
</FrameLayout>
`;

const WIDGET_COMPACT_PREVIEW_XML = `<?xml version="1.0" encoding="utf-8"?>
<LinearLayout xmlns:android="http://schemas.android.com/apk/res/android"
    android:layout_width="match_parent"
    android:layout_height="match_parent"
    android:background="@drawable/widget_starhelm_bg"
    android:orientation="horizontal"
    android:paddingStart="11dp"
    android:paddingEnd="10dp"
    android:paddingTop="10dp"
    android:paddingBottom="10dp">

    <LinearLayout android:layout_width="64dp" android:layout_height="match_parent" android:layout_marginEnd="8dp" android:gravity="center_vertical" android:orientation="vertical">
        <TextView android:layout_width="wrap_content" android:layout_height="wrap_content" android:singleLine="true" android:text="12月·周四" android:textColor="#8EA8D8" android:textSize="10sp" android:textStyle="bold" />
        <TextView android:layout_width="wrap_content" android:layout_height="wrap_content" android:singleLine="true" android:text="17" android:textColor="#F5F7FA" android:textSize="28sp" android:textStyle="bold" />
        <TextView android:layout_width="wrap_content" android:layout_height="wrap_content" android:singleLine="true" android:text="今日 3 项" android:textColor="#A7B0C0" android:textSize="10sp" />
    </LinearLayout>

    <LinearLayout android:layout_width="0dp" android:layout_height="match_parent" android:layout_weight="1" android:gravity="center_vertical" android:orientation="vertical">
        <LinearLayout android:layout_width="match_parent" android:layout_height="25dp" android:gravity="center_vertical" android:orientation="horizontal">
            <ImageView android:layout_width="13dp" android:layout_height="13dp" android:layout_marginEnd="6dp" android:src="@drawable/widget_cb_p5" />
            <TextView android:layout_width="match_parent" android:layout_height="wrap_content" android:ellipsize="end" android:singleLine="true" android:text="排查截图异常" android:textColor="#F2F4F8" android:textSize="11.5sp" />
        </LinearLayout>
        <LinearLayout android:layout_width="match_parent" android:layout_height="25dp" android:gravity="center_vertical" android:orientation="horizontal">
            <ImageView android:layout_width="13dp" android:layout_height="13dp" android:layout_marginEnd="6dp" android:src="@drawable/widget_cb_p3" />
            <TextView android:layout_width="match_parent" android:layout_height="wrap_content" android:ellipsize="end" android:singleLine="true" android:text="撰写工作周报" android:textColor="#F2F4F8" android:textSize="11.5sp" />
        </LinearLayout>
        <LinearLayout android:layout_width="match_parent" android:layout_height="25dp" android:gravity="center_vertical" android:orientation="horizontal">
            <ImageView android:layout_width="13dp" android:layout_height="13dp" android:layout_marginEnd="6dp" android:src="@drawable/widget_cb_p1" />
            <TextView android:layout_width="match_parent" android:layout_height="wrap_content" android:ellipsize="end" android:singleLine="true" android:text="监控群搭建" android:textColor="#F2F4F8" android:textSize="11.5sp" />
        </LinearLayout>
    </LinearLayout>
</LinearLayout>
`;

// ---------------------------------------------------------------------------
// Widget 4: 星舵快速添加 (4x1 Frosted Capsule Bar) + Picker Preview
// ---------------------------------------------------------------------------

const WIDGET_QUICKADD_LAYOUT_XML = `<?xml version="1.0" encoding="utf-8"?>
<FrameLayout xmlns:android="http://schemas.android.com/apk/res/android"
    android:id="@+id/qa_root"
    android:layout_width="match_parent"
    android:layout_height="match_parent">

    <ImageView
        android:id="@+id/widget_bg_image"
        android:layout_width="match_parent"
        android:layout_height="match_parent"
        android:contentDescription=""
        android:scaleType="fitXY"
        android:src="@drawable/widget_capsule_dark" />

    <LinearLayout
        android:layout_width="match_parent"
        android:layout_height="match_parent"
        android:gravity="center_vertical"
        android:orientation="horizontal"
        android:paddingStart="14dp"
        android:paddingEnd="10dp">

        <TextView
            android:id="@+id/qa_input_hint"
            android:layout_width="0dp"
            android:layout_height="match_parent"
            android:layout_weight="1"
            android:gravity="center_vertical"
            android:singleLine="true"
            android:text="＋ 快速记录待办…"
            android:textColor="#CFD6E4"
            android:textSize="14sp" />

        <TextView
            android:id="@+id/qa_today_pill"
            android:layout_width="wrap_content"
            android:layout_height="26dp"
            android:layout_marginEnd="6dp"
            android:background="@drawable/widget_pill_bg"
            android:gravity="center"
            android:paddingStart="8dp"
            android:paddingEnd="8dp"
            android:singleLine="true"
            android:text="今 0"
            android:textColor="#A7B0C0"
            android:textSize="11.5sp"
            android:textStyle="bold" />

        <ImageView
            android:id="@+id/qa_btn_calendar"
            android:layout_width="30dp"
            android:layout_height="30dp"
            android:layout_marginEnd="5dp"
            android:background="@drawable/widget_pill_bg"
            android:contentDescription="悬浮月历"
            android:padding="6dp"
            android:scaleType="centerInside"
            android:src="@drawable/ic_widget_calendar" />

        <ImageView
            android:id="@+id/qa_btn_settings"
            android:layout_width="30dp"
            android:layout_height="30dp"
            android:layout_marginEnd="5dp"
            android:background="@drawable/widget_pill_bg"
            android:contentDescription="小组件设置"
            android:padding="6dp"
            android:scaleType="centerInside"
            android:src="@drawable/ic_widget_settings" />

        <ImageView
            android:id="@+id/qa_btn_add"
            android:layout_width="34dp"
            android:layout_height="34dp"
            android:background="@drawable/widget_accent_circle"
            android:contentDescription="新建待办"
            android:padding="7dp"
            android:scaleType="centerInside"
            android:src="@drawable/ic_widget_add" />
    </LinearLayout>
</FrameLayout>
`;

const WIDGET_QUICKADD_PREVIEW_XML = `<?xml version="1.0" encoding="utf-8"?>
<LinearLayout xmlns:android="http://schemas.android.com/apk/res/android"
    android:layout_width="match_parent"
    android:layout_height="52dp"
    android:background="@drawable/widget_capsule_bg"
    android:gravity="center_vertical"
    android:orientation="horizontal"
    android:paddingStart="14dp"
    android:paddingEnd="10dp">

    <TextView
        android:layout_width="0dp"
        android:layout_height="wrap_content"
        android:layout_weight="1"
        android:singleLine="true"
        android:text="＋ 记录待办…"
        android:textColor="#CFD6E4"
        android:textSize="12.5sp" />

    <TextView
        android:layout_width="wrap_content"
        android:layout_height="24dp"
        android:layout_marginEnd="8dp"
        android:background="@drawable/widget_pill_bg"
        android:gravity="center"
        android:paddingStart="8dp"
        android:paddingEnd="8dp"
        android:text="今 3"
        android:textColor="#7BB4FF"
        android:textSize="11sp"
        android:textStyle="bold" />

    <ImageView
        android:layout_width="28dp"
        android:layout_height="28dp"
        android:layout_marginEnd="6dp"
        android:background="@drawable/widget_pill_bg"
        android:padding="6dp"
        android:src="@drawable/ic_widget_calendar" />

    <ImageView
        android:layout_width="30dp"
        android:layout_height="30dp"
        android:background="@drawable/widget_accent_circle"
        android:padding="6dp"
        android:src="@drawable/ic_widget_add" />
</LinearLayout>
`;

// ---------------------------------------------------------------------------
// Kotlin Native Layer: Lunar Engine + Store + Unified Updater + ActionActivity + 4 Providers + Services + Bridge
// ---------------------------------------------------------------------------

const WIDGET_LUNAR_KT = `package dev.starhelm.mobile.widget

import android.content.Context
import org.json.JSONObject
import java.util.Calendar
import java.util.Locale
import java.util.TimeZone
import kotlin.math.roundToInt

data class LunarDayInfo(
    val subLabel: String,
    val isFestivalOrTerm: Boolean,
    val statutory: String, // "rest" (休), "work" (班), ""
    val lunarFull: String,
    val solarTerm: String,
)

/**
 * Zero-dependency Chinese Lunar + 24 Solar Terms + 2025-2026 State Council 休/班 engine.
 * Exact parity with StarHelm Desktop Widget (ui/widget.js) and mobile/src/utils/lunar.ts.
 */
object StarHelmLunar {
    private val SOLAR_TERM_NAMES = arrayOf(
        "小寒", "大寒", "立春", "雨水", "惊蛰", "春分",
        "清明", "谷雨", "立夏", "小满", "芒种", "夏至",
        "小暑", "大暑", "立秋", "处暑", "白露", "秋分",
        "寒露", "霜降", "立冬", "小雪", "大雪", "冬至"
    )
    private val SOLAR_TERM_OFFSETS = longArrayOf(
        0L, 21208L, 42467L, 63836L, 85337L, 107014L,
        128867L, 150921L, 173149L, 195551L, 218072L, 240693L,
        263343L, 285989L, 308563L, 331033L, 353350L, 375494L,
        397447L, 419210L, 440795L, 462224L, 483532L, 504758L
    )
    private val LUNAR_MONTH_CN = arrayOf(
        "", "正月", "二月", "三月", "四月", "五月", "六月",
        "七月", "八月", "九月", "十月", "十一月", "腊月"
    )
    private val LUNAR_DAY_CN = arrayOf(
        "", "初一", "初二", "初三", "初四", "初五", "初六", "初七", "初八", "初九", "初十",
        "十一", "十二", "十三", "十四", "十五", "十六", "十七", "十八", "十九", "二十",
        "廿一", "廿二", "廿三", "廿四", "廿五", "廿六", "廿七", "廿八", "廿九", "三十"
    )

    private val SOLAR_HOLIDAYS_MAJOR = mapOf(
        "01-01" to "元旦",
        "05-01" to "劳动节",
        "10-01" to "国庆节",
    )
    private val SOLAR_FESTIVALS = mapOf(
        "02-14" to "情人节",
        "03-08" to "妇女节",
        "04-01" to "愚人节",
        "05-04" to "青年节",
        "06-01" to "儿童节",
        "07-01" to "建党节",
        "08-01" to "建军节",
        "09-10" to "教师节",
        "12-24" to "平安夜",
        "12-25" to "圣诞节",
    )
    private val LUNAR_HOLIDAYS_MAJOR = mapOf(
        "正月-1" to "春节",
        "五月-5" to "端午",
        "八月-15" to "中秋",
    )
    private val LUNAR_FESTIVALS = mapOf(
        "正月-15" to "元宵",
        "二月-2" to "龙抬头",
        "七月-7" to "七夕",
        "七月-15" to "中元",
        "九月-9" to "重阳",
        "腊月-8" to "腊八",
        "腊月-23" to "小年",
    )

    private val BASE_1900_UTC_MS: Long by lazy {
        Calendar.getInstance(TimeZone.getTimeZone("UTC")).apply {
            set(1900, 0, 6, 2, 5, 0)
            set(Calendar.MILLISECOND, 0)
        }.timeInMillis
    }

    private val STATUTORY_MAP: Map<String, String> by lazy {
        val m = HashMap<String, String>()
        fun mark(days: Array<String>, kind: String) {
            for (d in days) m[d] = kind
        }
        fun range(y: Int, mo: Int, d1: Int, d2: Int, kind: String) {
            for (d in d1..d2) {
                m[String.format(Locale.US, "%04d-%02d-%02d", y, mo, d)] = kind
            }
        }
        // 2025 State Council schedule
        mark(arrayOf("2025-01-01"), "rest")
        range(2025, 1, 28, 31, "rest")
        range(2025, 2, 1, 4, "rest")
        mark(arrayOf("2025-01-26", "2025-02-08"), "work")
        range(2025, 4, 4, 6, "rest")
        range(2025, 5, 1, 5, "rest")
        mark(arrayOf("2025-04-27"), "work")
        mark(arrayOf("2025-05-31", "2025-06-01", "2025-06-02"), "rest")
        range(2025, 10, 1, 8, "rest")
        mark(arrayOf("2025-09-28", "2025-10-11"), "work")
        // 2026 official State Council schedule
        range(2026, 1, 1, 3, "rest")
        mark(arrayOf("2026-01-04"), "work")
        range(2026, 2, 15, 23, "rest")
        mark(arrayOf("2026-02-14", "2026-02-28"), "work")
        range(2026, 4, 4, 6, "rest")
        range(2026, 5, 1, 5, "rest")
        mark(arrayOf("2026-05-09"), "work")
        range(2026, 6, 19, 21, "rest")
        range(2026, 9, 25, 27, "rest")
        range(2026, 10, 1, 7, "rest")
        mark(arrayOf("2026-09-20", "2026-10-10"), "work")
        m
    }

    private val termYearCache = HashMap<Int, HashMap<String, String>>()
    private val dayCache = HashMap<String, LunarDayInfo>()
    @Volatile
    private var dynamicRestMap: Map<String, String> = emptyMap()
    @Volatile
    private var dynamicLoaded = false

    private fun isValidYmd(s: String): Boolean {
        if (s.length != 10 || s[4] != '-' || s[7] != '-') return false
        for (i in 0 until 10) {
            if (i == 4 || i == 7) continue
            if (s[i] !in '0'..'9') return false
        }
        return true
    }

    @Synchronized
    fun updateDynamicHolidays(obj: JSONObject?) {
        val next = HashMap<String, String>()
        if (obj != null) {
            val keys = obj.keys()
            while (keys.hasNext()) {
                val origKey = keys.next()
                val ymd = origKey.trim()
                if (!isValidYmd(ymd)) continue
                val v = obj.optString(origKey, "").trim().lowercase(Locale.US)
                when (v) {
                    "off", "rest" -> next[ymd] = "rest"
                    "work" -> next[ymd] = "work"
                }
            }
        }
        dynamicRestMap = next
        dynamicLoaded = true
        dayCache.clear()
    }

    @Synchronized
    fun ensureHolidaysLoaded(context: Context) {
        if (dynamicLoaded) return
        dynamicRestMap = StarHelmWidgetStore.loadHolidaysMap(context)
        dynamicLoaded = true
        dayCache.clear()
    }

    fun getStatutoryRestType(ymd: String): String {
        return dynamicRestMap[ymd] ?: STATUTORY_MAP[ymd] ?: ""
    }

    @Synchronized
    private fun getSolarTerm(year: Int, month1: Int, day: Int): String {
        var ym = termYearCache[year]
        if (ym == null) {
            ym = HashMap()
            val utc = Calendar.getInstance(TimeZone.getTimeZone("UTC"))
            for (i in 0 until 24) {
                val ms = (31556925974.7 * (year - 1900) + SOLAR_TERM_OFFSETS[i] * 60000.0 + BASE_1900_UTC_MS).toLong()
                utc.timeInMillis = ms
                val m1 = (i / 2) + 1
                val d = utc.get(Calendar.DAY_OF_MONTH)
                ym[String.format(Locale.US, "%02d-%02d", m1, d)] = SOLAR_TERM_NAMES[i]
            }
            if (year == 2026) {
                ym["06-05"] = "芒种"
                ym.remove("06-06")
            }
            if (termYearCache.size > 16) termYearCache.clear()
            termYearCache[year] = ym
        }
        return ym[String.format(Locale.US, "%02d-%02d", month1, day)] ?: ""
    }

    // 1900-2100 Chinese Lunar bitmask table (zero ICU/ChineseCalendar dependency — 100x-1000x faster!)
    // Exact parity with mobile/src/utils/lunar.ts:
    // Bits 0..3: leap month (1..12, 0 if none); bit 16: leap month has 30 days;
    // bits 15..4: normal months 1..12 length (1=30 days, 0=29 days; month 1 = bit 15).
    private fun daysFromCivil(y: Int, m: Int, d: Int): Int {
        val yr = if (m <= 2) y - 1 else y
        val era = (if (yr >= 0) yr else yr - 399) / 400
        val yoe = yr - era * 400
        val mp = if (m > 2) m - 3 else m + 9
        val doy = (153 * mp + 2) / 5 + d - 1
        val doe = yoe * 365 + yoe / 4 - yoe / 100 + doy
        return era * 146097 + doe - 719468
    }

    private val LUNAR_START_CIVIL_DAY: Int = daysFromCivil(1900, 1, 31)
    private val LUNAR_INFO = intArrayOf(
        0x04bd8, 0x04ae0, 0x0a570, 0x054d5, 0x0d260, 0x0d950, 0x16554, 0x056a0, 0x09ad0, 0x055d2,
        0x04ae0, 0x0a5b6, 0x0a4d0, 0x0d250, 0x1d255, 0x0b540, 0x0d6a0, 0x18da3, 0x095b0, 0x14977,
        0x04970, 0x0a4b0, 0x1b0b6, 0x06a50, 0x06d40, 0x1ab54, 0x02b60, 0x09570, 0x052f2, 0x04970,
        0x06566, 0x0d4a0, 0x0ea50, 0x16a95, 0x05ad0, 0x02b60, 0x186e3, 0x092e0, 0x1c8d7, 0x0c950,
        0x0d4a0, 0x1d8a6, 0x0b550, 0x056a0, 0x1a5b4, 0x025d0, 0x092d0, 0x0d2b2, 0x0a950, 0x0b557,
        0x06ca0, 0x0b550, 0x15355, 0x04db0, 0x025b0, 0x18573, 0x052b0, 0x0a9a8, 0x0e950, 0x06aa0,
        0x0aea6, 0x0ab50, 0x04b60, 0x0aae4, 0x0a570, 0x05260, 0x0f263, 0x0d950, 0x05b57, 0x056a0,
        0x096d0, 0x04dd5, 0x04ad0, 0x0a4d0, 0x0d4d4, 0x0d250, 0x0d558, 0x0b540, 0x0b6a0, 0x195a6,
        0x095b0, 0x049b0, 0x0a974, 0x0a4b0, 0x0b27a, 0x06a50, 0x06d40, 0x1ad47, 0x0ab60, 0x09570,
        0x04af5, 0x04970, 0x064b0, 0x074a3, 0x0ea50, 0x06b58, 0x05ac0, 0x0ab60, 0x096e5, 0x092e0,
        0x0c960, 0x0d954, 0x0d4a0, 0x0da50, 0x07552, 0x056a0, 0x0abb7, 0x025d0, 0x092d0, 0x0cab5,
        0x0a950, 0x0b4a0, 0x0bca4, 0x0ad50, 0x055d9, 0x04ba0, 0x0a5b0, 0x15176, 0x05270, 0x0a930,
        0x07954, 0x06aa0, 0x0ad50, 0x05b52, 0x04b60, 0x0a6e6, 0x0a4e0, 0x0d260, 0x0ea65, 0x0d520,
        0x0daa0, 0x076a3, 0x096d0, 0x04afb, 0x04ad0, 0x0a4d0, 0x1d0b6, 0x0d250, 0x0d520, 0x0dd45,
        0x0b5a0, 0x056d0, 0x055b2, 0x049b0, 0x0a577, 0x0a4b0, 0x0aa50, 0x1b255, 0x06d20, 0x0ada0,
        0x14b63, 0x09370, 0x049f8, 0x04970, 0x064b0, 0x168a6, 0x0ea50, 0x06b20, 0x1a6c4, 0x0aae0,
        0x092e0, 0x0d2e3, 0x0c960, 0x0d557, 0x0d4a0, 0x0da50, 0x05d55, 0x056a0, 0x0a6d0, 0x055d4,
        0x092d0, 0x0a9b8, 0x0a950, 0x0b4a0, 0x0b6a6, 0x0ad50, 0x055a0, 0x0aba4, 0x0a5b0, 0x052b0,
        0x0b273, 0x06930, 0x07337, 0x06aa0, 0x0ad50, 0x14b55, 0x04b60, 0x0a570, 0x054e4, 0x0d160,
        0x0e968, 0x0d520, 0x0daa0, 0x16aa6, 0x056d0, 0x04ae0, 0x0a9d4, 0x0a2d0, 0x0d150, 0x0f252,
        0x0d520,
    )
    private val LUNAR_YEAR_DAYS: IntArray by lazy {
        IntArray(LUNAR_INFO.size) { idx ->
            val info = LUNAR_INFO[idx]
            var sum = 348
            var bit = 0x8000
            while (bit > 0x8) {
                if ((info and bit) != 0) sum += 1
                bit = bit shr 1
            }
            val leap = info and 0xf
            if (leap != 0) sum += if ((info and 0x10000) != 0) 30 else 29
            sum
        }
    }
    private val LUNAR_YEAR_CUMULATIVE: IntArray by lazy {
        val arr = IntArray(LUNAR_INFO.size + 1)
        for (i in LUNAR_INFO.indices) {
            arr[i + 1] = arr[i] + LUNAR_YEAR_DAYS[i]
        }
        arr
    }

    private fun readLunarPartsFromOffset(dayOffset: Int): Triple<String, Int, Boolean>? {
        val cum = LUNAR_YEAR_CUMULATIVE
        if (dayOffset < 0 || dayOffset >= cum[LUNAR_INFO.size]) return null
        val maxIdx = LUNAR_INFO.size - 1
        var idx = (dayOffset / 365.2422).toInt().coerceIn(0, maxIdx)
        while (idx < maxIdx && dayOffset >= cum[idx + 1]) idx++
        while (idx > 0 && dayOffset < cum[idx]) idx--
        var offset = dayOffset - cum[idx]
        val info = LUNAR_INFO[idx]
        val leap = info and 0xf
        var isLeap = false
        var lm = 1
        while (lm <= 12) {
            val md = if ((info and (0x8000 shr (lm - 1))) != 0) 30 else 29
            if (offset < md) break
            offset -= md
            if (leap == lm) {
                val lmd = if ((info and 0x10000) != 0) 30 else 29
                if (offset < lmd) {
                    isLeap = true
                    break
                }
                offset -= lmd
            }
            lm++
        }
        val baseMonth = if (lm in 1..12) LUNAR_MONTH_CN[lm] else "\${lm}月"
        val mName = if (isLeap) "闰\$baseMonth" else baseMonth
        return Triple(mName, offset + 1, isLeap)
    }

    private fun readLunarParts(year: Int, month1: Int, day: Int): Triple<String, Int, Boolean>? {
        return readLunarPartsFromOffset(daysFromCivil(year, month1, day) - LUNAR_START_CIVIL_DAY)
    }

    @Synchronized
    fun getDayInfo(year: Int, month1: Int, day: Int): LunarDayInfo {
        val ymd = String.format(Locale.US, "%04d-%02d-%02d", year, month1, day)
        dayCache[ymd]?.let { return it }

        val md = String.format(Locale.US, "%02d-%02d", month1, day)
        val statutory = getStatutoryRestType(ymd)
        val solarTerm = getSolarTerm(year, month1, day)
        val dayOffset = daysFromCivil(year, month1, day) - LUNAR_START_CIVIL_DAY
        val lunar = readLunarPartsFromOffset(dayOffset)

        var lunarMonthDisplay = ""
        var lunarDayCn = ""
        var lunarFull = ""
        var isEve = false
        var lunarKey = ""

        if (lunar != null) {
            val (mName, lDay, isLeap) = lunar
            lunarMonthDisplay = when (mName) {
                "十一月" -> "冬月"
                "闰十一月" -> "闰冬月"
                else -> mName
            }
            lunarDayCn = if (lDay in 1..30) LUNAR_DAY_CN[lDay] else lDay.toString()
            lunarFull = mName + lunarDayCn
            if (!isLeap) {
                lunarKey = "\$mName-\$lDay"
                if (mName == "腊月" && lDay >= 29) {
                    val tom = readLunarPartsFromOffset(dayOffset + 1)
                    if (tom != null && !tom.third && tom.first == "正月" && tom.second == 1) {
                        isEve = true
                    }
                }
            }
        }

        var subLabel = ""
        var isFestOrTerm = false
        when {
            isEve -> {
                subLabel = "除夕"
                isFestOrTerm = true
            }
            LUNAR_HOLIDAYS_MAJOR.containsKey(lunarKey) -> {
                subLabel = LUNAR_HOLIDAYS_MAJOR[lunarKey] ?: ""
                isFestOrTerm = true
            }
            SOLAR_HOLIDAYS_MAJOR.containsKey(md) -> {
                subLabel = SOLAR_HOLIDAYS_MAJOR[md] ?: ""
                isFestOrTerm = true
            }
            solarTerm == "清明" -> {
                subLabel = "清明"
                isFestOrTerm = true
            }
            LUNAR_FESTIVALS.containsKey(lunarKey) -> {
                subLabel = LUNAR_FESTIVALS[lunarKey] ?: ""
                isFestOrTerm = true
            }
            SOLAR_FESTIVALS.containsKey(md) -> {
                subLabel = SOLAR_FESTIVALS[md] ?: ""
                isFestOrTerm = true
            }
            solarTerm.isNotBlank() -> {
                subLabel = solarTerm
                isFestOrTerm = true
            }
            lunar != null && lunar.second == 1 -> {
                subLabel = lunarMonthDisplay
            }
            lunarDayCn.isNotBlank() -> {
                subLabel = lunarDayCn
            }
        }

        val info = LunarDayInfo(subLabel, isFestOrTerm, statutory, lunarFull, solarTerm)
        if (dayCache.size > 450) dayCache.clear()
        dayCache[ymd] = info
        return info
    }
}
`;

const WIDGET_STORE_KT = `package dev.starhelm.mobile.widget

import android.appwidget.AppWidgetManager
import android.content.Context
import android.content.Intent
import android.graphics.Color
import android.net.Uri
import android.util.TypedValue
import android.view.View
import android.widget.RemoteViews
import dev.starhelm.mobile.R
import org.json.JSONArray
import org.json.JSONObject
import java.io.File
import java.net.URLDecoder
import java.util.Calendar
import java.util.Locale

data class WidgetAttachmentItem(
    val id: String,
    val name: String,
    val kind: String,
    val mimeType: String,
    val target: String,
    val previewUrl: String,
    val sizeBytes: Long,
)

data class WidgetAppearanceConfig(
    val theme: String = "dark",
    val opacity: Int = 88,
    val fontSize: String = "medium",
    val defaultView: String = "today",
    val showStatusBar: Boolean = true,
    val showDueDate: Boolean = true,
    val showOverdue: Boolean = true,
) {
    fun isLight(): Boolean = theme == "light"

    fun titleSp(): Float = when (fontSize) {
        "small" -> 13.5f
        "large" -> 19f
        "xlarge" -> 22.5f
        else -> 16f
    }

    fun dueSp(): Float = when (fontSize) {
        "small" -> 11.5f
        "large" -> 15.5f
        "xlarge" -> 17.5f
        else -> 13.5f
    }

    fun headerSp(): Float = when (fontSize) {
        "small" -> 17f
        "large" -> 23f
        "xlarge" -> 26f
        else -> 20f
    }

    fun pillSp(): Float = when (fontSize) {
        "small" -> 12.5f
        "large" -> 16f
        "xlarge" -> 18f
        else -> 14f
    }

    fun calDaySp(): Float = when (fontSize) {
        "small" -> 12.5f
        "large" -> 16f
        "xlarge" -> 18f
        else -> 14f
    }

    fun calMetaSp(): Float = when (fontSize) {
        "small" -> 11f
        "large" -> 14f
        "xlarge" -> 15.5f
        else -> 12.5f
    }

    fun calSubSp(): Float = when (fontSize) {
        "small" -> 13f
        "large" -> 16.5f
        "xlarge" -> 18.5f
        else -> 14.5f
    }

    fun primaryTextColor(): Int = if (isLight()) Color.parseColor("#161B26") else Color.parseColor("#F5F7FA")
    fun secondaryTextColor(): Int = if (isLight()) Color.parseColor("#475569") else Color.parseColor("#C2CAD8")
    fun mutedTextColor(): Int = if (isLight()) Color.parseColor("#64748B") else Color.parseColor("#8C92A0")
    fun pillInactiveBg(): Int = if (isLight()) R.drawable.widget_pill_light_bg else R.drawable.widget_pill_bg
    fun calCellNormalBg(): Int = if (isLight()) R.drawable.widget_cal_cell_light_normal else R.drawable.widget_cal_cell_normal
    fun iconChevron(): Int = if (isLight()) R.drawable.ic_widget_chevron_light else R.drawable.ic_widget_chevron
    fun iconCalendar(): Int = if (isLight()) R.drawable.ic_widget_calendar_light else R.drawable.ic_widget_calendar
    fun iconAdd(): Int = if (isLight()) R.drawable.ic_widget_add_light else R.drawable.ic_widget_add
    fun iconSettings(): Int = if (isLight()) R.drawable.ic_widget_settings_light else R.drawable.ic_widget_settings
    fun iconRefresh(): Int = if (isLight()) R.drawable.ic_widget_refresh_light else R.drawable.ic_widget_refresh
    fun iconSearch(): Int = if (isLight()) R.drawable.ic_widget_search_light else R.drawable.ic_widget_search
    fun iconPrev(): Int = if (isLight()) R.drawable.ic_widget_prev_light else R.drawable.ic_widget_prev
    fun iconNext(): Int = if (isLight()) R.drawable.ic_widget_next_light else R.drawable.ic_widget_next

    fun bgDrawableRes(capsule: Boolean = false): Int {
        return if (capsule) {
            when (theme) {
                "light" -> R.drawable.widget_capsule_light
                "amoled" -> R.drawable.widget_capsule_amoled
                else -> R.drawable.widget_capsule_dark
            }
        } else {
            when (theme) {
                "light" -> R.drawable.widget_bg_light
                "amoled" -> R.drawable.widget_bg_amoled
                else -> R.drawable.widget_bg_dark
            }
        }
    }
}

data class WidgetStationItem(
    val id: String,
    val name: String,
    val ready: Boolean,
)

data class WidgetPeerItem(
    val hostId: String,
    val hostName: String,
    val online: Boolean,
    val activeRuns: Int = 0,
)

data class WidgetListRow(
    val isSection: Boolean,
    val sectionTitle: String = "",
    val isOverdueSection: Boolean = false,
    val task: WidgetTaskItem? = null,
)

data class WidgetTaskItem(
    val id: String,
    val title: String,
    val description: String,
    val attachments: List<WidgetAttachmentItem>,
    val latestSummary: String,
    val source: String,
    val sourceLabel: String,
    val sourceStatus: String,
    val sourceAssignee: String,
    val tags: List<String>,
    val repoName: String,
    val stationId: String,
    val model: String,
    val checkpointTitle: String,
    val splitCount: Int,
    val releaseStage: String,
    val updatedLabel: String,
    val status: String,
    val priority: Int,
    val dueAt: String,
    val dueYmd: String,
    val dueLabel: String,
    val overdue: Boolean,
    val isToday: Boolean,
    val isTomorrow: Boolean,
    val inNext7Days: Boolean,
    val startAt: String = "",
    val startYmd: String = "",
    val spanLabel: String = "",
    val pinned: Boolean = false,
    val syncKey: String = "",
    val ownerHostName: String = "",
    val targetHostName: String = "",
)

object StarHelmWidgetStore {
    private const val PREFS_NAME = "starhelm_widget_prefs"
    private const val KEY_TASKS = "tasks_json"
    private const val KEY_IMAGE_CACHE = "image_cache_json"
    private const val KEY_HOLIDAYS = "calendar_holidays_json"
    private const val KEY_STATIONS = "stations_json"
    private const val KEY_PEERS = "peers_json"
    private const val KEY_PENDING = "pending_actions_json"
    private const val KEY_PENDING_CREATES = "pending_creates_json"
    private const val KEY_RECENT_COMPLETED = "recent_completed_json"
    private const val RECENT_COMPLETED_TTL_MS = 60_000L
    private const val KEY_VIEW = "current_view"
    private const val KEY_STATUS_FILTER = "current_status_filter"
    private const val KEY_CAL_YEAR = "cal_year"
    private const val KEY_CAL_MONTH = "cal_month"
    private const val KEY_CAL_SELECTED_YMD = "cal_selected_ymd"
    private const val KEY_CAL_WEEK_COLLAPSED = "cal_week_collapsed"
    private const val KEY_CAL_LAST_TAP_YMD = "cal_last_tap_ymd"
    private const val KEY_CAL_LAST_TAP_MS = "cal_last_tap_ms"
    private const val KEY_CFG_THEME = "cfg_theme"
    private const val KEY_CFG_OPACITY = "cfg_opacity"
    private const val KEY_CFG_FONT_SIZE = "cfg_font_size"
    private const val KEY_CFG_DEFAULT_VIEW = "cfg_default_view"
    private const val KEY_CFG_SHOW_STATUS = "cfg_show_status_bar"
    private const val KEY_CFG_SHOW_DUE = "cfg_show_due_date"
    private const val KEY_CFG_SHOW_OVERDUE = "cfg_show_overdue"
    private const val KEY_SNAPSHOT_TODAY_YMD = "snapshot_today_ymd"

    private val OTHER_STATUSES = setOf("queued", "needs_me", "paused", "failed")
    private val YMD_PREFIX_RE = Regex("^(\\\\d{4}-\\\\d{2}-\\\\d{2})")
    private val CLOCK_TIME_RE = Regex("(?:T|\\\\s+)(\\\\d{1,2}:\\\\d{2})")

    private data class ParsedWidgetSnapshot(
        val rawTasksJson: String,
        val rawPendingJson: String,
        val snapshotTodayYmd: String,
        val activeItems: List<WidgetTaskItem>,
        val shelvedItems: List<WidgetTaskItem>,
        val byDateMap: HashMap<String, MutableList<WidgetTaskItem>>,
        val longSpanItems: List<WidgetTaskItem>,
    )

    @Volatile
    private var cachedSnapshot: ParsedWidgetSnapshot? = null

    fun invalidateSnapshotCache() {
        cachedSnapshot = null
    }

    fun updateAllWidgetTypes(context: Context) {
        StarHelmLunar.ensureHolidaysLoaded(context)
        StarHelmWidgetProvider.updateAllWidgets(context)
        StarHelmCalendarWidgetProvider.updateAllWidgets(context)
        StarHelmCompactWidgetProvider.updateAllWidgets(context)
        StarHelmQuickAddWidgetProvider.updateAllWidgets(context)
    }

    /**
     * Samsung One UI Launcher shrinks RemoteViews inside AppWidgetHostView via hsResizeRatio (~0.714 on Ultra).
     * Compensate automatically so 小/标准/大/特大 render at their true intended visual sizes on every OEM!
     */
    fun launcherScaleCompensation(mgr: AppWidgetManager, appWidgetId: Int): Float {
        return try {
            val opts = mgr.getAppWidgetOptions(appWidgetId)
            val hsRatio = opts?.getFloat("hsResizeRatio", 1f) ?: 1f
            if (hsRatio in 0.55f..0.95f) (1f / hsRatio).coerceIn(1f, 1.42f) else 1f
        } catch (_: Exception) {
            1f
        }
    }

    @Synchronized
    fun getConfig(context: Context): WidgetAppearanceConfig {
        val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        return WidgetAppearanceConfig(
            theme = prefs.getString(KEY_CFG_THEME, "dark") ?: "dark",
            opacity = prefs.getInt(KEY_CFG_OPACITY, 88).coerceIn(0, 100),
            fontSize = prefs.getString(KEY_CFG_FONT_SIZE, "medium") ?: "medium",
            defaultView = prefs.getString(KEY_CFG_DEFAULT_VIEW, "today") ?: "today",
            showStatusBar = prefs.getBoolean(KEY_CFG_SHOW_STATUS, true),
            showDueDate = prefs.getBoolean(KEY_CFG_SHOW_DUE, true),
            showOverdue = prefs.getBoolean(KEY_CFG_SHOW_OVERDUE, true),
        )
    }

    @Synchronized
    fun saveConfig(context: Context, cfg: WidgetAppearanceConfig) {
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .edit()
            .putString(KEY_CFG_THEME, cfg.theme)
            .putInt(KEY_CFG_OPACITY, cfg.opacity.coerceIn(0, 100))
            .putString(KEY_CFG_FONT_SIZE, cfg.fontSize)
            .putString(KEY_CFG_DEFAULT_VIEW, cfg.defaultView)
            .putBoolean(KEY_CFG_SHOW_STATUS, cfg.showStatusBar)
            .putBoolean(KEY_CFG_SHOW_DUE, cfg.showDueDate)
            .putBoolean(KEY_CFG_SHOW_OVERDUE, cfg.showOverdue)
            .apply()
    }

    @Synchronized
    fun setCurrentView(context: Context, view: String) {
        val safe = when (view) {
            "tomorrow", "week", "all" -> view
            else -> "today"
        }
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .edit()
            .putString(KEY_VIEW, safe)
            .apply()
    }

    fun applyBackground(views: RemoteViews, cfg: WidgetAppearanceConfig, capsule: Boolean = false) {
        views.setImageViewResource(R.id.widget_bg_image, cfg.bgDrawableRes(capsule))
        val alphaInt = ((cfg.opacity.coerceIn(0, 100) * 255) / 100)
        views.setInt(R.id.widget_bg_image, "setImageAlpha", alphaInt)
    }

    fun extractYmd(raw: String): String {
        val m = YMD_PREFIX_RE.find(raw.trim())
        return m?.groupValues?.getOrNull(1) ?: ""
    }

    fun extractClockTime(raw: String): String {
        val m = CLOCK_TIME_RE.find(raw.trim())
        val t = m?.groupValues?.getOrNull(1) ?: return ""
        val parts = t.split(":")
        val hh = parts.getOrNull(0)?.toIntOrNull() ?: return ""
        val mm = parts.getOrNull(1)?.toIntOrNull() ?: return ""
        if (hh == 0 && mm == 0) return ""
        return String.format(Locale.US, "%02d:%02d", hh, mm)
    }

    private fun applyScheduleFields(obj: JSONObject, startRaw: String, dueRaw: String) {
        val now = Calendar.getInstance()
        val todayYmd = formatYmd(now.get(Calendar.YEAR), now.get(Calendar.MONTH), now.get(Calendar.DAY_OF_MONTH))
        val tom = Calendar.getInstance().apply { add(Calendar.DAY_OF_MONTH, 1) }
        val tomYmd = formatYmd(tom.get(Calendar.YEAR), tom.get(Calendar.MONTH), tom.get(Calendar.DAY_OF_MONTH))
        val wkEnd = Calendar.getInstance().apply { add(Calendar.DAY_OF_MONTH, 6) }
        val wkEndYmd = formatYmd(wkEnd.get(Calendar.YEAR), wkEnd.get(Calendar.MONTH), wkEnd.get(Calendar.DAY_OF_MONTH))

        val startYmd = extractYmd(startRaw)
        val dueYmd = extractYmd(dueRaw)
        val clock = extractClockTime(dueRaw)
        val hasSpan = startYmd.isNotBlank() && dueYmd.isNotBlank() && startYmd < dueYmd
        val spanLabel = if (hasSpan) "\${startYmd.substring(5)}~\${dueYmd.substring(5)}" else ""

        fun spansDay(dayYmd: String): Boolean {
            if (startYmd.isNotBlank() && dueYmd.isNotBlank() && startYmd <= dueYmd) {
                return startYmd <= dayYmd && dayYmd <= dueYmd
            }
            if (dueYmd.isNotBlank()) return dueYmd == dayYmd
            if (startYmd.isNotBlank()) return startYmd == dayYmd
            return false
        }

        val isToday = spansDay(todayYmd)
        val isTomorrow = spansDay(tomYmd)
        val inNext7Days = (startYmd.isNotBlank() && dueYmd.isNotBlank() && startYmd <= wkEndYmd && dueYmd >= todayYmd) ||
            (dueYmd.isNotBlank() && dueYmd >= todayYmd && dueYmd <= wkEndYmd) ||
            (dueYmd.isBlank() && startYmd.isNotBlank() && startYmd >= todayYmd && startYmd <= wkEndYmd)
        val overdue = dueYmd.isNotBlank() && dueYmd < todayYmd
        val dueLabel = when {
            dueYmd == todayYmd -> if (clock.isNotBlank()) clock else "今天"
            dueYmd == tomYmd -> if (clock.isNotBlank()) "明天 \$clock" else "明天"
            dueYmd.length == 10 -> if (clock.isNotBlank()) "\${dueYmd.substring(5)} \$clock" else dueYmd.substring(5)
            startYmd == todayYmd -> "今天"
            startYmd == tomYmd -> "明天"
            startYmd.length == 10 -> startYmd.substring(5)
            else -> ""
        }
        obj.put("startAt", startRaw)
        obj.put("startYmd", startYmd)
        obj.put("spanLabel", spanLabel)
        obj.put("dueAt", dueRaw)
        obj.put("dueYmd", dueYmd)
        obj.put("dueLabel", dueLabel)
        obj.put("overdue", overdue)
        obj.put("isToday", isToday)
        obj.put("isTomorrow", isTomorrow)
        obj.put("inNext7Days", inNext7Days)
    }

    private fun buildTaskJsonObject(
        id: String,
        title: String,
        description: String,
        dueRaw: String,
        priority: Int,
        startAt: String = "",
        pinned: Boolean = false,
        status: String = "inbox",
        stationId: String = "",
        syncKey: String = "",
    ): JSONObject {
        return JSONObject().apply {
            put("id", id)
            put("syncKey", syncKey.ifBlank { "local:mob_\$id" })
            put("title", title)
            put("description", description)
            put("status", status)
            put("priority", priority)
            put("pinned", pinned)
            put("source", "local")
            put("sourceLabel", "离线暂存")
            put("stationId", stationId)
            applyScheduleFields(this, startAt, dueRaw)
        }
    }

    private fun computePendingStatusOverridesLocked(context: Context): Map<String, String> {
        val raw = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getString(KEY_PENDING, "[]") ?: "[]"
        val out = HashMap<String, String>()
        try {
            val arr = JSONArray(raw)
            for (i in 0 until arr.length()) {
                val obj = arr.optJSONObject(i) ?: continue
                val tid = obj.optString("taskId").trim()
                val sk = obj.optString("syncKey").trim()
                if (tid.isBlank() && sk.isBlank()) continue
                val nextSt = when (obj.optString("action")) {
                    "complete" -> "done"
                    "reopen" -> "inbox"
                    "shelve" -> "shelved"
                    "dispatch" -> "queued"
                    else -> null
                } ?: continue
                if (tid.isNotBlank()) out[tid] = nextSt
                if (sk.isNotBlank()) out["sk:\$sk"] = nextSt
            }
        } catch (_: Exception) {
        }
        return out
    }

    private fun computePendingFieldOverridesLocked(context: Context): Pair<Map<String, JSONObject>, Set<String>> {
        val raw = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getString(KEY_PENDING, "[]") ?: "[]"
        val edits = HashMap<String, JSONObject>()
        val pinToggled = HashSet<String>()
        val editKeys = arrayOf("title", "description", "startAt", "due", "priority")
        try {
            val arr = JSONArray(raw)
            for (i in 0 until arr.length()) {
                val obj = arr.optJSONObject(i) ?: continue
                val tid = obj.optString("taskId").trim()
                val sk = obj.optString("syncKey").trim()
                if (tid.isBlank() && sk.isBlank()) continue
                when (obj.optString("action")) {
                    "edit_task" -> {
                        val p = obj.optJSONObject("payload") ?: continue
                        val targets = ArrayList<String>(2)
                        if (tid.isNotBlank()) targets.add(tid)
                        if (sk.isNotBlank()) targets.add("sk:\$sk")
                        for (k in targets) {
                            val merged = edits[k] ?: JSONObject()
                            for (field in editKeys) {
                                if (p.has(field) && !p.isNull(field)) {
                                    merged.put(field, p.get(field))
                                }
                            }
                            edits[k] = merged
                        }
                    }
                    "toggle_pin" -> {
                        if (tid.isNotBlank()) {
                            if (!pinToggled.add(tid)) pinToggled.remove(tid)
                        }
                        if (sk.isNotBlank()) {
                            val skKey = "sk:\$sk"
                            if (!pinToggled.add(skKey)) pinToggled.remove(skKey)
                        }
                    }
                }
            }
        } catch (_: Exception) {
        }
        return Pair(edits, pinToggled)
    }

    private fun loadRecentCompletedKeysLocked(context: Context): Set<String> {
        val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        val raw = prefs.getString(KEY_RECENT_COMPLETED, "{}") ?: "{}"
        val now = System.currentTimeMillis()
        val active = HashSet<String>()
        try {
            val obj = JSONObject(raw)
            val pruned = JSONObject()
            var dirty = false
            val iter = obj.keys()
            while (iter.hasNext()) {
                val k = iter.next()
                val ts = obj.optLong(k, 0L)
                if (ts > 0L && (now - ts) in 0..RECENT_COMPLETED_TTL_MS) {
                    active.add(k)
                    pruned.put(k, ts)
                } else {
                    dirty = true
                }
            }
            if (dirty) {
                prefs.edit().putString(KEY_RECENT_COMPLETED, pruned.toString()).apply()
            }
        } catch (_: Exception) {
        }
        return active
    }

    private fun buildRecentCompletedJsonLocked(prefs: android.content.SharedPreferences, taskId: String, syncKey: String): String {
        val now = System.currentTimeMillis()
        return try {
            val obj = try { JSONObject(prefs.getString(KEY_RECENT_COMPLETED, "{}") ?: "{}") } catch (_: Exception) { JSONObject() }
            val next = JSONObject()
            val iter = obj.keys()
            while (iter.hasNext()) {
                val k = iter.next()
                val ts = obj.optLong(k, 0L)
                if (ts > 0L && (now - ts) in 0..RECENT_COMPLETED_TTL_MS) {
                    next.put(k, ts)
                }
            }
            if (taskId.isNotBlank()) next.put(taskId.trim(), now)
            if (syncKey.isNotBlank()) next.put("sk:\${syncKey.trim()}", now)
            next.toString()
        } catch (_: Exception) {
            "{}"
        }
    }

    private fun buildClearedRecentCompletedJsonLocked(prefs: android.content.SharedPreferences, taskId: String, syncKey: String): String? {
        return try {
            val obj = JSONObject(prefs.getString(KEY_RECENT_COMPLETED, "{}") ?: "{}")
            var changed = false
            if (taskId.isNotBlank() && obj.has(taskId.trim())) {
                obj.remove(taskId.trim())
                changed = true
            }
            if (syncKey.isNotBlank() && obj.has("sk:\${syncKey.trim()}")) {
                obj.remove("sk:\${syncKey.trim()}")
                changed = true
            }
            if (changed) obj.toString() else null
        } catch (_: Exception) {
            null
        }
    }

    private fun recordRecentCompletedLocked(context: Context, taskId: String, syncKey: String) {
        val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        prefs.edit().putString(KEY_RECENT_COMPLETED, buildRecentCompletedJsonLocked(prefs, taskId, syncKey)).apply()
    }

    private fun clearRecentCompletedLocked(context: Context, taskId: String, syncKey: String) {
        val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        val next = buildClearedRecentCompletedJsonLocked(prefs, taskId, syncKey)
        if (next != null) {
            prefs.edit().putString(KEY_RECENT_COMPLETED, next).apply()
        }
    }

    private fun pendingCompletedIdsLocked(context: Context): Set<String> {
        return computePendingStatusOverridesLocked(context).filterValues { it == "done" }.keys
    }

    @Synchronized
    fun saveStationsJson(context: Context, json: String) {
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .edit()
            .putString(KEY_STATIONS, json)
            .apply()
    }

    @Synchronized
    fun loadStations(context: Context): List<WidgetStationItem> {
        val raw = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getString(KEY_STATIONS, "[]") ?: "[]"
        val out = ArrayList<WidgetStationItem>()
        try {
            val arr = JSONArray(raw)
            for (i in 0 until arr.length()) {
                val obj = arr.optJSONObject(i) ?: continue
                val id = obj.optString("id", "").trim()
                if (id.isBlank()) continue
                out.add(
                    WidgetStationItem(
                        id = id,
                        name = obj.optString("name", id).ifBlank { id },
                        ready = obj.optBoolean("ready", false),
                    )
                )
            }
        } catch (_: Exception) {
        }
        return out
    }

    @Synchronized
    fun savePeersJson(context: Context, json: String) {
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .edit()
            .putString(KEY_PEERS, json)
            .apply()
    }

    @Synchronized
    fun loadPeers(context: Context): List<WidgetPeerItem> {
        val raw = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getString(KEY_PEERS, "[]") ?: "[]"
        val out = ArrayList<WidgetPeerItem>()
        try {
            val arr = JSONArray(raw)
            for (i in 0 until arr.length()) {
                val obj = arr.optJSONObject(i) ?: continue
                val hostId = obj.optString("hostId", "").trim()
                if (hostId.isBlank()) continue
                out.add(
                    WidgetPeerItem(
                        hostId = hostId,
                        hostName = obj.optString("hostName", hostId).ifBlank { hostId },
                        online = obj.optBoolean("online", false),
                        activeRuns = obj.optInt("activeRuns", 0).coerceAtLeast(0),
                    )
                )
            }
        } catch (_: Exception) {
        }
        return out
    }

    @Synchronized
    fun isCalendarWeekCollapsed(context: Context): Boolean {
        return context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getBoolean(KEY_CAL_WEEK_COLLAPSED, false)
    }

    @Synchronized
    fun setCalendarWeekCollapsed(context: Context, collapsed: Boolean) {
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .edit()
            .putBoolean(KEY_CAL_WEEK_COLLAPSED, collapsed)
            .apply()
    }

    @Synchronized
    fun toggleCalendarWeekCollapsed(context: Context): Boolean {
        val next = !isCalendarWeekCollapsed(context)
        setCalendarWeekCollapsed(context, next)
        return next
    }

    @Synchronized
    fun recordCalendarTapAndCheckDouble(context: Context, ymd: String): Boolean {
        val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        val prevYmd = prefs.getString(KEY_CAL_LAST_TAP_YMD, "") ?: ""
        val prevMs = prefs.getLong(KEY_CAL_LAST_TAP_MS, 0L)
        val now = System.currentTimeMillis()
        val isDouble = ymd.isNotBlank() && ymd == prevYmd && (now - prevMs) in 0L..2500L
        prefs.edit()
            .putString(KEY_CAL_LAST_TAP_YMD, ymd)
            .putLong(KEY_CAL_LAST_TAP_MS, now)
            .apply()
        return isDouble
    }

    private fun extractTasksArray(raw: String): JSONArray {
        val trimmed = raw.trim()
        if (trimmed.isEmpty()) return JSONArray()
        if (trimmed.startsWith("{")) {
            val root = JSONObject(trimmed)
            return root.optJSONArray("tasks")
                ?: root.optJSONArray("items")
                ?: JSONArray()
        }
        return JSONArray(trimmed)
    }

    private fun parseImageCacheObject(obj: JSONObject?): Map<String, String> {
        if (obj == null) return emptyMap()
        val out = LinkedHashMap<String, String>()
        val keys = obj.keys()
        while (keys.hasNext()) {
            val k = keys.next()?.trim().orEmpty()
            if (k.isEmpty()) continue
            val v = obj.optString(k, "").trim()
            if (v.isNotEmpty()) out[k] = v
        }
        return out
    }

    @Synchronized
    fun saveImageCacheJson(context: Context, json: String) {
        val trimmed = json.trim()
        val normalized = try {
            if (trimmed.startsWith("{")) JSONObject(trimmed).toString() else "{}"
        } catch (_: Exception) {
            "{}"
        }
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .edit()
            .putString(KEY_IMAGE_CACHE, normalized)
            .apply()
        invalidateSnapshotCache()
    }

    @Synchronized
    fun loadImageCache(context: Context): Map<String, String> {
        val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        val rawCache = prefs.getString(KEY_IMAGE_CACHE, "")?.trim().orEmpty()
        if (rawCache.startsWith("{")) {
            try {
                return parseImageCacheObject(JSONObject(rawCache))
            } catch (_: Exception) {
            }
        }
        val rawTasks = prefs.getString(KEY_TASKS, "")?.trim().orEmpty()
        if (rawTasks.startsWith("{")) {
            try {
                return parseImageCacheObject(JSONObject(rawTasks).optJSONObject("imageCache"))
            } catch (_: Exception) {
            }
        }
        return emptyMap()
    }

    private fun isInsideAllowedLocalDir(context: Context, canonicalPath: String): Boolean {
        val allowedRoots = ArrayList<String>(2)
        try {
            val cacheRoot = context.cacheDir?.canonicalPath
            if (!cacheRoot.isNullOrBlank()) allowedRoots.add(cacheRoot)
        } catch (_: Exception) {
        }
        try {
            val filesRoot = context.filesDir?.canonicalPath
            if (!filesRoot.isNullOrBlank()) allowedRoots.add(filesRoot)
        } catch (_: Exception) {
        }
        for (root in allowedRoots) {
            val prefix = if (root.endsWith(File.separator)) root else root + File.separator
            if (canonicalPath.startsWith(prefix)) {
                return true
            }
        }
        return false
    }

    fun normalizeLocalFilePath(context: Context, src: String): String? {
        val raw = src.trim()
        if (raw.isEmpty()) return null
        val candidates = ArrayList<String>(3)
        when {
            raw.startsWith("file://", ignoreCase = true) -> {
                val parsed = try { Uri.parse(raw).path } catch (_: Exception) { null }
                if (!parsed.isNullOrBlank()) candidates.add(parsed)
                val stripped = raw.substring(7).substringBefore('?').substringBefore('#')
                if (stripped.isNotBlank()) {
                    candidates.add(stripped)
                    val decoded = try { URLDecoder.decode(stripped, "UTF-8") } catch (_: Exception) { stripped }
                    if (decoded != stripped) candidates.add(decoded)
                }
            }
            raw.startsWith("file:/", ignoreCase = true) -> {
                val parsed = try { Uri.parse(raw).path } catch (_: Exception) { null }
                if (!parsed.isNullOrBlank()) candidates.add(parsed)
                val stripped = raw.substring(5).substringBefore('?').substringBefore('#')
                if (stripped.isNotBlank()) {
                    candidates.add(stripped)
                    val decoded = try { URLDecoder.decode(stripped, "UTF-8") } catch (_: Exception) { stripped }
                    if (decoded != stripped) candidates.add(decoded)
                }
            }
            raw.startsWith("/") -> {
                candidates.add(raw)
                if (raw.contains("%")) {
                    val decoded = try { URLDecoder.decode(raw, "UTF-8") } catch (_: Exception) { raw }
                    if (decoded != raw) candidates.add(decoded)
                }
            }
            else -> return null
        }
        for (cand in candidates) {
            val cleanPath = cand.trim()
            if (cleanPath.isEmpty()) continue
            val f = File(cleanPath)
            val canonical = try { f.canonicalPath } catch (_: Exception) { continue }
            if (!isInsideAllowedLocalDir(context, canonical)) continue
            if (f.exists() && f.isFile && f.length() > 0L) return canonical
        }
        return null
    }

    fun resolveLocalImagePath(context: Context, src: String, imageCache: Map<String, String> = emptyMap()): String? {
        val key = src.trim()
        if (key.isEmpty()) return null
        imageCache[key]?.let { cached ->
            normalizeLocalFilePath(context, cached)?.let { return it }
        }
        if (key.startsWith("dingtalk-media://", ignoreCase = true)) {
            val mediaId = key.substring("dingtalk-media://".length).trim()
            if (mediaId.isNotEmpty()) {
                imageCache[mediaId]?.let { cached ->
                    normalizeLocalFilePath(context, cached)?.let { return it }
                }
                imageCache["mediaId=\$mediaId"]?.let { cached ->
                    normalizeLocalFilePath(context, cached)?.let { return it }
                }
            }
        }
        normalizeLocalFilePath(context, key)?.let { return it }
        return null
    }

    fun loadHolidaysMap(context: Context): Map<String, String> {
        val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        val raw = prefs.getString(KEY_HOLIDAYS, null)?.trim().orEmpty()
        if (raw.isEmpty()) return emptyMap()
        val out = HashMap<String, String>()
        try {
            val obj = JSONObject(raw)
            val keys = obj.keys()
            while (keys.hasNext()) {
                val origKey = keys.next()
                val ymd = origKey.trim()
                if (ymd.length != 10 || ymd[4] != '-' || ymd[7] != '-') continue
                var digitsOk = true
                for (i in 0 until 10) {
                    if (i == 4 || i == 7) continue
                    if (ymd[i] !in '0'..'9') {
                        digitsOk = false
                        break
                    }
                }
                if (!digitsOk) continue
                val v = obj.optString(origKey, "").trim().lowercase(Locale.US)
                when (v) {
                    "off", "rest" -> out[ymd] = "rest"
                    "work" -> out[ymd] = "work"
                }
            }
        } catch (_: Exception) {
        }
        return out
    }

    @Synchronized
    fun saveTasksJson(context: Context, json: String) {
        val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        val statusOverrides = computePendingStatusOverridesLocked(context)
        val (editOverrides, pinToggledKeys) = computePendingFieldOverridesLocked(context)
        val recentCompleted = loadRecentCompletedKeysLocked(context)
        val pendingCreatesRaw = prefs.getString(KEY_PENDING_CREATES, "[]") ?: "[]"
        var nextImageCacheJson: String? = null
        var nextHolidaysJson: String? = null
        var nextHolidaysObj: JSONObject? = null
        val finalJson = try {
            val trimmed = json.trim()
            val arr = if (trimmed.startsWith("{")) {
                val root = JSONObject(trimmed)
                if (root.has("imageCache")) {
                    nextImageCacheJson = root.optJSONObject("imageCache")?.toString() ?: "{}"
                }
                if (root.has("holidays")) {
                    val hObj = root.optJSONObject("holidays")
                    if (hObj != null) {
                        nextHolidaysObj = hObj
                        nextHolidaysJson = hObj.toString()
                    }
                }
                root.optJSONArray("tasks") ?: root.optJSONArray("items") ?: JSONArray()
            } else {
                JSONArray(if (trimmed.isEmpty()) "[]" else trimmed)
            }
            val next = JSONArray()
            val seen = HashSet<String>()
            val seenSyncKeys = HashSet<String>()
            // Prepend unsynced native widget quick-add drafts so a JS refresh never drops them before drain!
            val creates = JSONArray(pendingCreatesRaw)
            for (i in 0 until creates.length()) {
                val c = creates.optJSONObject(i) ?: continue
                val cid = c.optString("id").trim()
                val csk = c.optString("syncKey", "").trim()
                if (cid.isBlank() || statusOverrides[cid] == "done" || seen.contains(cid)) continue
                if (csk.isNotBlank() && seenSyncKeys.contains(csk)) continue
                seen.add(cid)
                if (csk.isNotBlank()) seenSyncKeys.add(csk)
                val draftPatch = editOverrides[cid] ?: (if (csk.isNotBlank()) editOverrides["sk:\$csk"] else null)
                val draftPinned = pinToggledKeys.contains(cid) || (csk.isNotBlank() && pinToggledKeys.contains("sk:\$csk"))
                val draftTitle = if (draftPatch != null && draftPatch.has("title")) draftPatch.optString("title", c.optString("title", "")) else c.optString("title", "")
                val draftDesc = if (draftPatch != null && draftPatch.has("description")) draftPatch.optString("description", c.optString("description", "")) else c.optString("description", "")
                val draftDue = if (draftPatch != null && draftPatch.has("due")) draftPatch.optString("due", c.optString("due", "")) else c.optString("due", "")
                val draftPrio = if (draftPatch != null && draftPatch.has("priority")) draftPatch.optInt("priority", c.optInt("priority", 0)) else c.optInt("priority", 0)
                val draftStart = if (draftPatch != null && draftPatch.has("startAt")) draftPatch.optString("startAt", c.optString("startAt", "")) else c.optString("startAt", "")
                val draftStatus = statusOverrides[cid]
                    ?: (if (c.optBoolean("dispatchAfter", false)) "queued" else "inbox")
                next.put(
                    buildTaskJsonObject(
                        cid,
                        draftTitle,
                        draftDesc,
                        draftDue,
                        draftPrio,
                        draftStart,
                        draftPinned,
                        draftStatus,
                        c.optString("stationId", ""),
                        csk,
                    )
                )
            }
            for (i in 0 until arr.length()) {
                val obj = arr.optJSONObject(i) ?: continue
                val tid = obj.optString("id").trim()
                val sk = obj.optString("syncKey").trim()
                if (tid.isNotBlank() && seen.contains(tid)) continue
                if (sk.isNotBlank() && seenSyncKeys.contains(sk)) continue
                val overrideSt = statusOverrides[tid] ?: (if (sk.isNotBlank()) statusOverrides["sk:\$sk"] else null)
                if (overrideSt != null) {
                    obj.put("status", overrideSt)
                } else if ((tid.isNotBlank() && recentCompleted.contains(tid)) || (sk.isNotBlank() && recentCompleted.contains("sk:\$sk"))) {
                    // Grace-period tombstone prevents stale multi-host/background snapshots from resurrecting a just-completed task.
                    obj.put("status", "done")
                }
                val editPatch = editOverrides[tid] ?: (if (sk.isNotBlank()) editOverrides["sk:\$sk"] else null)
                if (editPatch != null) {
                    if (editPatch.has("title")) obj.put("title", editPatch.optString("title", obj.optString("title", "")))
                    if (editPatch.has("description")) obj.put("description", editPatch.optString("description", obj.optString("description", "")))
                    if (editPatch.has("priority")) obj.put("priority", editPatch.optInt("priority", obj.optInt("priority", 0)))
                    if (editPatch.has("startAt") || editPatch.has("due")) {
                        val nextStart = if (editPatch.has("startAt")) editPatch.optString("startAt", "") else obj.optString("startAt", "")
                        val nextDue = if (editPatch.has("due")) editPatch.optString("due", "") else obj.optString("dueAt", obj.optString("dueYmd", ""))
                        applyScheduleFields(obj, nextStart, nextDue)
                    }
                }
                val pinToggled = (tid.isNotBlank() && pinToggledKeys.contains(tid)) || (sk.isNotBlank() && pinToggledKeys.contains("sk:\$sk"))
                if (pinToggled) {
                    obj.put("pinned", !obj.optBoolean("pinned", false))
                }
                if (tid.isNotBlank()) seen.add(tid)
                if (sk.isNotBlank()) seenSyncKeys.add(sk)
                next.put(obj)
            }
            next.toString()
        } catch (_: Exception) {
            try { extractTasksArray(json).toString() } catch (_: Exception) { "[]" }
        }
        invalidateSnapshotCache()
        val nowCal = Calendar.getInstance()
        val savedTodayYmd = formatYmd(nowCal.get(Calendar.YEAR), nowCal.get(Calendar.MONTH), nowCal.get(Calendar.DAY_OF_MONTH))
        val editor = prefs.edit()
            .putString(KEY_TASKS, finalJson)
            .putString(KEY_SNAPSHOT_TODAY_YMD, savedTodayYmd)
        if (nextImageCacheJson != null) {
            editor.putString(KEY_IMAGE_CACHE, nextImageCacheJson)
        }
        if (nextHolidaysJson != null) {
            editor.putString(KEY_HOLIDAYS, nextHolidaysJson)
        }
        editor.apply()
        if (nextHolidaysObj != null) {
            StarHelmLunar.updateDynamicHolidays(nextHolidaysObj)
        }
    }

    @Synchronized
    fun addTaskOffline(
        context: Context,
        title: String,
        description: String,
        dueRaw: String,
        priority: Int,
        startAt: String = "",
        dispatchAfter: Boolean = false,
        stationId: String = "",
        targetHostId: String = "",
    ): String {
        val id = "widget_\${System.currentTimeMillis()}_\${(1000..9999).random()}"
        val syncKey = "local:mob_\$id"
        val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        val taskObj = buildTaskJsonObject(
            id,
            title,
            description,
            dueRaw,
            priority,
            startAt,
            false,
            if (dispatchAfter) "queued" else "inbox",
            stationId,
            syncKey,
        )
        val editor = prefs.edit()
        try {
            val cur = extractTasksArray(prefs.getString(KEY_TASKS, "[]") ?: "[]")
            val next = JSONArray()
            next.put(taskObj)
            for (i in 0 until cur.length()) {
                next.put(cur.get(i))
            }
            editor.putString(KEY_TASKS, next.toString())
        } catch (_: Exception) {
        }
        try {
            val creates = JSONArray(prefs.getString(KEY_PENDING_CREATES, "[]") ?: "[]")
            val draft = JSONObject().apply {
                put("id", id)
                put("syncKey", syncKey)
                put("title", title)
                put("description", description)
                put("startAt", startAt)
                put("due", dueRaw)
                put("priority", priority)
                put("dispatchAfter", dispatchAfter)
                if (stationId.isNotBlank()) put("stationId", stationId)
                if (targetHostId.isNotBlank()) put("targetHostId", targetHostId)
                put("createdAt", System.currentTimeMillis())
            }
            creates.put(draft)
            editor.putString(KEY_PENDING_CREATES, creates.toString())
        } catch (_: Exception) {
        }
        invalidateSnapshotCache()
        editor.apply()
        return id
    }

    @Synchronized
    fun getPendingCreatesJson(context: Context): String {
        return context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getString(KEY_PENDING_CREATES, "[]") ?: "[]"
    }

    @Synchronized
    fun removePendingCreates(context: Context, idsJson: String) {
        val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        try {
            val idsArr = JSONArray(idsJson)
            val removeSet = HashSet<String>()
            for (i in 0 until idsArr.length()) {
                val id = idsArr.optString(i)
                if (id.isNotBlank()) removeSet.add(id)
            }
            if (removeSet.isEmpty()) return
            val createsArr = JSONArray(prefs.getString(KEY_PENDING_CREATES, "[]") ?: "[]")
            val kept = JSONArray()
            for (i in 0 until createsArr.length()) {
                val obj = createsArr.optJSONObject(i) ?: continue
                if (!removeSet.contains(obj.optString("id"))) {
                    kept.put(obj)
                }
            }
            prefs.edit().putString(KEY_PENDING_CREATES, kept.toString()).apply()
        } catch (_: Exception) {
        }
    }

    @Synchronized
    fun loadTasksJson(context: Context): String {
        return context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getString(KEY_TASKS, "[]") ?: "[]"
    }

    @Synchronized
    fun getPendingCompletedIds(context: Context): Set<String> = pendingCompletedIdsLocked(context)

    @Synchronized
    fun getCurrentView(context: Context): String {
        return context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getString(KEY_VIEW, "today") ?: "today"
    }

    @Synchronized
    fun cycleView(context: Context): String {
        val next = when (getCurrentView(context)) {
            "today" -> "tomorrow"
            "tomorrow" -> "week"
            "week" -> "all"
            else -> "today"
        }
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .edit()
            .putString(KEY_VIEW, next)
            .apply()
        return next
    }

    @Synchronized
    fun getStatusFilter(context: Context): String {
        return context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getString(KEY_STATUS_FILTER, "all") ?: "all"
    }

    @Synchronized
    fun setStatusFilter(context: Context, status: String) {
        val safe = when (status) {
            "inbox", "running", "review", "other", "shelved" -> status
            else -> "all"
        }
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .edit()
            .putString(KEY_STATUS_FILTER, safe)
            .apply()
    }

    @Synchronized
    fun getCalendarState(context: Context): Triple<Int, Int, String> {
        val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        val now = Calendar.getInstance()
        val curY = now.get(Calendar.YEAR)
        val curM = now.get(Calendar.MONTH)
        val todayYmd = formatYmd(curY, curM, now.get(Calendar.DAY_OF_MONTH))
        val y = prefs.getInt(KEY_CAL_YEAR, curY)
        val m = prefs.getInt(KEY_CAL_MONTH, curM)
        val sel = prefs.getString(KEY_CAL_SELECTED_YMD, todayYmd) ?: todayYmd
        return Triple(y, m, sel)
    }

    @Synchronized
    fun shiftCalendarMonth(context: Context, deltaMonths: Int) {
        val (y, m, _) = getCalendarState(context)
        val cal = Calendar.getInstance()
        cal.set(y, m, 1)
        cal.add(Calendar.MONTH, deltaMonths)
        val ny = cal.get(Calendar.YEAR)
        val nm = cal.get(Calendar.MONTH)
        val now = Calendar.getInstance()
        val sel = if (ny == now.get(Calendar.YEAR) && nm == now.get(Calendar.MONTH)) {
            formatYmd(ny, nm, now.get(Calendar.DAY_OF_MONTH))
        } else {
            formatYmd(ny, nm, 1)
        }
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .edit()
            .putInt(KEY_CAL_YEAR, ny)
            .putInt(KEY_CAL_MONTH, nm)
            .putString(KEY_CAL_SELECTED_YMD, sel)
            .apply()
    }

    @Synchronized
    fun resetCalendarToToday(context: Context) {
        val now = Calendar.getInstance()
        val y = now.get(Calendar.YEAR)
        val m = now.get(Calendar.MONTH)
        val sel = formatYmd(y, m, now.get(Calendar.DAY_OF_MONTH))
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .edit()
            .putInt(KEY_CAL_YEAR, y)
            .putInt(KEY_CAL_MONTH, m)
            .putString(KEY_CAL_SELECTED_YMD, sel)
            .apply()
    }

    @Synchronized
    fun selectCalendarDay(context: Context, ymd: String) {
        val parts = ymd.split("-")
        val edit = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE).edit()
        edit.putString(KEY_CAL_SELECTED_YMD, ymd)
        if (parts.size == 3) {
            val y = parts[0].toIntOrNull()
            val m = parts[1].toIntOrNull()
            if (y != null && m != null && m in 1..12) {
                edit.putInt(KEY_CAL_YEAR, y)
                edit.putInt(KEY_CAL_MONTH, m - 1)
            }
        }
        edit.apply()
    }

    fun formatYmd(year: Int, monthZeroBased: Int, day: Int): String {
        return String.format(Locale.US, "%04d-%02d-%02d", year, monthZeroBased + 1, day)
    }

    fun viewDisplayLabel(view: String): String {
        return when (view) {
            "tomorrow" -> "明天"
            "week" -> "最近7天"
            "all" -> "所有"
            else -> "今天"
        }
    }

    fun emptyMessageForView(view: String): String {
        return when (view) {
            "tomorrow" -> "明天暂无待办 · 点标题切换时间范围"
            "week" -> "最近 7 天暂无待办 · 点右上角 + 添加"
            "all" -> "暂无待办 · 点右上角 + 快速添加"
            else -> "今天暂无待办 · 点右上角 + 快速添加"
        }
    }

    private fun parseTaskObject(
        obj: JSONObject,
        todayYmd: String = "",
        tomYmd: String = "",
        plus7Ymd: String = "",
        recomputeDateFlags: Boolean = false,
    ): WidgetTaskItem? {
        val tid = obj.optString("id", "")
        if (tid.isBlank()) return null
        val status = obj.optString("status", "inbox")
        val tagList = ArrayList<String>()
        val tArr = obj.optJSONArray("tags")
        if (tArr != null) {
            for (j in 0 until tArr.length()) {
                val tv = tArr.optString(j, "").trim()
                if (tv.isNotBlank()) tagList.add(tv)
            }
        }
        val attList = ArrayList<WidgetAttachmentItem>()
        val aArr = obj.optJSONArray("attachments")
        if (aArr != null) {
            for (j in 0 until aArr.length()) {
                val ao = aArr.optJSONObject(j) ?: continue
                val t = ao.optString("target", "").trim()
                val p = ao.optString("previewUrl", "").trim()
                if (t.isBlank() && p.isBlank()) continue
                attList.add(
                    WidgetAttachmentItem(
                        id = ao.optString("id", "att_\$j"),
                        name = ao.optString("name", ""),
                        kind = ao.optString("kind", "file"),
                        mimeType = ao.optString("mimeType", ""),
                        target = t,
                        previewUrl = p,
                        sizeBytes = ao.optLong("sizeBytes", 0L),
                    )
                )
            }
        }
        val dueYmd = obj.optString("dueYmd", "")
        val startYmd = obj.optString("startYmd", "")
        var effOverdue = obj.optBoolean("overdue", false)
        var effIsToday = obj.optBoolean("isToday", false)
        var effIsTomorrow = obj.optBoolean("isTomorrow", false)
        var effInNext7 = obj.optBoolean("inNext7Days", false)
        if (recomputeDateFlags && todayYmd.isNotBlank()) {
            val hasSpan = startYmd.isNotBlank() && dueYmd.isNotBlank() && startYmd <= dueYmd
            val singleYmd = dueYmd.ifBlank { startYmd }
            effOverdue = dueYmd.isNotBlank() && dueYmd < todayYmd
            effIsToday = if (hasSpan) {
                todayYmd >= startYmd && todayYmd <= dueYmd
            } else {
                singleYmd == todayYmd
            }
            effIsTomorrow = if (hasSpan) {
                tomYmd.isNotBlank() && tomYmd >= startYmd && tomYmd <= dueYmd
            } else {
                tomYmd.isNotBlank() && singleYmd == tomYmd
            }
            effInNext7 = if (hasSpan) {
                plus7Ymd.isNotBlank() && startYmd <= plus7Ymd && dueYmd >= todayYmd
            } else {
                plus7Ymd.isNotBlank() && singleYmd.isNotBlank() && singleYmd >= todayYmd && singleYmd <= plus7Ymd
            }
        }
        return WidgetTaskItem(
            id = tid,
            title = obj.optString("title", ""),
            description = obj.optString("description", ""),
            attachments = attList,
            latestSummary = obj.optString("latestSummary", ""),
            source = obj.optString("source", ""),
            sourceLabel = obj.optString("sourceLabel", ""),
            sourceStatus = obj.optString("sourceStatus", ""),
            sourceAssignee = obj.optString("sourceAssignee", ""),
            tags = tagList,
            repoName = obj.optString("repoName", ""),
            stationId = obj.optString("stationId", ""),
            model = obj.optString("model", ""),
            checkpointTitle = obj.optString("checkpointTitle", ""),
            splitCount = obj.optInt("splitCount", 0),
            releaseStage = obj.optString("releaseStage", ""),
            updatedLabel = obj.optString("updatedLabel", ""),
            status = status,
            priority = obj.optInt("priority", 0),
            dueAt = obj.optString("dueAt", ""),
            dueYmd = dueYmd,
            dueLabel = obj.optString("dueLabel", ""),
            overdue = effOverdue,
            isToday = effIsToday,
            isTomorrow = effIsTomorrow,
            inNext7Days = effInNext7,
            startAt = obj.optString("startAt", ""),
            startYmd = startYmd,
            spanLabel = obj.optString("spanLabel", ""),
            pinned = obj.optBoolean("pinned", false),
            syncKey = obj.optString("syncKey", ""),
            ownerHostName = obj.optString("ownerHostName", ""),
            targetHostName = obj.optString("targetHostName", ""),
        )
    }

    fun taskMatchesDate(item: WidgetTaskItem, ymd: String): Boolean {
        if (ymd.isBlank()) return false
        if (item.startYmd.isNotBlank() && item.dueYmd.isNotBlank() && item.startYmd <= item.dueYmd) {
            return ymd >= item.startYmd && ymd <= item.dueYmd
        }
        if (item.dueYmd.isNotBlank()) return item.dueYmd == ymd
        if (item.startYmd.isNotBlank()) return item.startYmd == ymd
        return false
    }

    @Synchronized
    private fun getParsedSnapshotLocked(context: Context): ParsedWidgetSnapshot {
        val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        val rawTasks = prefs.getString(KEY_TASKS, "[]") ?: "[]"
        val rawPending = prefs.getString(KEY_PENDING, "[]") ?: "[]"
        val nowCal = Calendar.getInstance()
        val todayYmd = formatYmd(nowCal.get(Calendar.YEAR), nowCal.get(Calendar.MONTH), nowCal.get(Calendar.DAY_OF_MONTH))
        val existing = cachedSnapshot
        if (
            existing != null &&
            existing.rawTasksJson == rawTasks &&
            existing.rawPendingJson == rawPending &&
            existing.snapshotTodayYmd == todayYmd
        ) {
            return existing
        }

        val savedSnapshotYmd = prefs.getString(KEY_SNAPSHOT_TODAY_YMD, "") ?: ""
        val recomputeDateFlags = savedSnapshotYmd != todayYmd
        val tomCal = (nowCal.clone() as Calendar).apply { add(Calendar.DAY_OF_MONTH, 1) }
        val tomYmd = formatYmd(tomCal.get(Calendar.YEAR), tomCal.get(Calendar.MONTH), tomCal.get(Calendar.DAY_OF_MONTH))
        val weekCal = (nowCal.clone() as Calendar).apply { add(Calendar.DAY_OF_MONTH, 7) }
        val plus7Ymd = formatYmd(weekCal.get(Calendar.YEAR), weekCal.get(Calendar.MONTH), weekCal.get(Calendar.DAY_OF_MONTH))

        val pendingDone = pendingCompletedIdsLocked(context)
        val active = ArrayList<WidgetTaskItem>()
        val shelved = ArrayList<WidgetTaskItem>()
        try {
            val arr = extractTasksArray(rawTasks)
            for (i in 0 until arr.length()) {
                val obj: JSONObject = arr.optJSONObject(i) ?: continue
                val tid = obj.optString("id", "")
                val sk = obj.optString("syncKey", "").trim()
                if (tid.isBlank() || pendingDone.contains(tid) || (sk.isNotBlank() && pendingDone.contains("sk:\$sk"))) continue
                val status = obj.optString("status", "inbox")
                if (status == "done" || status == "cancelled" || status == "archived") {
                    continue
                }
                val item = parseTaskObject(obj, todayYmd, tomYmd, plus7Ymd, recomputeDateFlags) ?: continue
                if (status == "shelved") {
                    shelved.add(item)
                } else {
                    active.add(item)
                }
            }
            active.sortWith(
                compareByDescending<WidgetTaskItem> { it.pinned }
                    .thenByDescending { it.overdue }
                    .thenByDescending { it.priority }
                    .thenBy { if (it.dueYmd.isBlank()) "9999-99-99" else it.dueYmd }
            )
        } catch (_: Exception) {
        }

        val byDate = HashMap<String, MutableList<WidgetTaskItem>>()
        val longSpans = ArrayList<WidgetTaskItem>()
        val spanCal = Calendar.getInstance()
        for (item in active) {
            if (item.startYmd.length == 10 && item.dueYmd.length == 10 && item.startYmd < item.dueYmd) {
                val sp = item.startYmd.split("-")
                val sy = sp.getOrNull(0)?.toIntOrNull()
                val sm = sp.getOrNull(1)?.toIntOrNull()
                val sd = sp.getOrNull(2)?.toIntOrNull()
                if (sy != null && sm != null && sd != null && sm in 1..12 && sd in 1..31) {
                    spanCal.set(sy, sm - 1, sd, 12, 0, 0)
                    var days = 0
                    var exceeded = false
                    while (true) {
                        val ymd = formatYmd(spanCal.get(Calendar.YEAR), spanCal.get(Calendar.MONTH), spanCal.get(Calendar.DAY_OF_MONTH))
                        if (ymd > item.dueYmd) break
                        byDate.getOrPut(ymd) { ArrayList() }.add(item)
                        days++
                        if (days > 62) {
                            exceeded = true
                            break
                        }
                        spanCal.add(Calendar.DAY_OF_MONTH, 1)
                    }
                    if (exceeded) longSpans.add(item)
                } else {
                    longSpans.add(item)
                }
            } else {
                val singleYmd = item.dueYmd.ifBlank { item.startYmd }
                if (singleYmd.isNotBlank()) {
                    byDate.getOrPut(singleYmd) { ArrayList() }.add(item)
                }
            }
        }

        val snap = ParsedWidgetSnapshot(
            rawTasksJson = rawTasks,
            rawPendingJson = rawPending,
            snapshotTodayYmd = todayYmd,
            activeItems = active,
            shelvedItems = shelved,
            byDateMap = byDate,
            longSpanItems = longSpans,
        )
        cachedSnapshot = snap
        return snap
    }

    fun loadAllActiveItems(context: Context): List<WidgetTaskItem> {
        return getParsedSnapshotLocked(context).activeItems
    }

    fun loadShelvedItems(context: Context): List<WidgetTaskItem> {
        return getParsedSnapshotLocked(context).shelvedItems
    }

    fun loadAllCachedItems(context: Context, includeShelved: Boolean = false): List<WidgetTaskItem> {
        val snap = getParsedSnapshotLocked(context)
        return if (includeShelved) snap.activeItems + snap.shelvedItems else snap.activeItems
    }

    fun countByStatusForView(context: Context, view: String = getCurrentView(context)): Map<String, Int> {
        val cfg = getConfig(context)
        val all = loadAllActiveItems(context)
        val scoped = all.filter { item ->
            when (view) {
                "tomorrow" -> item.isTomorrow
                "week" -> (if (cfg.showOverdue) item.overdue else false) || item.inNext7Days
                "all" -> true
                else -> (if (cfg.showOverdue) item.overdue else false) || item.isToday
            }
        }
        var inbox = 0
        var running = 0
        var review = 0
        var other = 0
        var overdue = 0
        for (item in scoped) {
            if (item.overdue) overdue++
            when (item.status) {
                "inbox" -> inbox++
                "running" -> running++
                "review" -> review++
                else -> if (OTHER_STATUSES.contains(item.status)) other++
            }
        }
        val shelved = loadShelvedItems(context).size
        return mapOf(
            "all" to scoped.size,
            "inbox" to inbox,
            "running" to running,
            "review" to review,
            "other" to other,
            "shelved" to shelved,
            "overdue" to overdue,
        )
    }

    fun loadFilteredItems(
        context: Context,
        view: String = getCurrentView(context),
        statusFilter: String = getStatusFilter(context),
        maxItems: Int = 50,
    ): List<WidgetTaskItem> {
        if (statusFilter == "shelved") {
            val sh = loadShelvedItems(context)
            return if (sh.size > maxItems) sh.subList(0, maxItems) else sh
        }
        val cfg = getConfig(context)
        val all = loadAllActiveItems(context)
        val next = all.filter { item ->
            val timeOk = when (view) {
                "tomorrow" -> item.isTomorrow
                "week" -> (if (cfg.showOverdue) item.overdue else false) || item.inNext7Days
                "all" -> true
                else -> (if (cfg.showOverdue) item.overdue else false) || item.isToday
            }
            val statusOk = when (statusFilter) {
                "inbox" -> item.status == "inbox"
                "running" -> item.status == "running"
                "review" -> item.status == "review"
                "other" -> OTHER_STATUSES.contains(item.status)
                else -> true
            }
            timeOk && statusOk
        }
        return if (next.size > maxItems) next.subList(0, maxItems) else next
    }

    fun loadItemsForDate(context: Context, ymd: String): List<WidgetTaskItem> {
        if (ymd.isBlank()) return emptyList()
        val snap = getParsedSnapshotLocked(context)
        val base = snap.byDateMap[ymd]
        if (snap.longSpanItems.isEmpty()) {
            return base ?: emptyList()
        }
        val extra = snap.longSpanItems.filter { taskMatchesDate(it, ymd) && (base == null || base.none { b -> b.id == it.id }) }
        return if (extra.isEmpty()) (base ?: emptyList()) else (base.orEmpty() + extra)
    }

    fun buildDisplayRows(items: List<WidgetTaskItem>, view: String): List<WidgetListRow> {
        if (items.isEmpty()) return emptyList()
        val pinnedBucket = ArrayList<WidgetTaskItem>()
        val overdueBucket = ArrayList<WidgetTaskItem>()
        val todayBucket = ArrayList<WidgetTaskItem>()
        val tomorrowBucket = ArrayList<WidgetTaskItem>()
        val upcomingBucket = ArrayList<WidgetTaskItem>()
        val undatedBucket = ArrayList<WidgetTaskItem>()

        for (item in items) {
            when {
                item.pinned -> pinnedBucket.add(item)
                item.overdue -> overdueBucket.add(item)
                item.isToday -> todayBucket.add(item)
                item.isTomorrow -> tomorrowBucket.add(item)
                item.dueYmd.isNotBlank() || item.startYmd.isNotBlank() -> upcomingBucket.add(item)
                else -> undatedBucket.add(item)
            }
        }
        val groups = ArrayList<Triple<String, Boolean, List<WidgetTaskItem>>>()
        if (pinnedBucket.isNotEmpty()) groups.add(Triple("★ 置顶 · \${pinnedBucket.size}", false, pinnedBucket))
        if (overdueBucket.isNotEmpty()) groups.add(Triple("已逾期 · \${overdueBucket.size}", true, overdueBucket))
        if (todayBucket.isNotEmpty()) groups.add(Triple("今天 · \${todayBucket.size}", false, todayBucket))
        if (tomorrowBucket.isNotEmpty()) groups.add(Triple("明天 · \${tomorrowBucket.size}", false, tomorrowBucket))
        if (upcomingBucket.isNotEmpty()) groups.add(Triple("后续安排 · \${upcomingBucket.size}", false, upcomingBucket))
        if (undatedBucket.isNotEmpty()) groups.add(Triple("未设日期 · \${undatedBucket.size}", false, undatedBucket))

        val showHeaders = groups.size >= 2 || (groups.size == 1 && groups[0].second && view == "today")
        val rows = ArrayList<WidgetListRow>(items.size + groups.size)
        for ((title, isOverdueSec, list) in groups) {
            if (showHeaders) {
                rows.add(WidgetListRow(isSection = true, sectionTitle = title, isOverdueSection = isOverdueSec))
            }
            for (t in list) {
                rows.add(WidgetListRow(isSection = false, task = t))
            }
        }
        return rows
    }

    fun buildSectionRemoteViews(
        context: Context,
        title: String,
        isOverdue: Boolean,
        scaleComp: Float = 1f,
        cfg: WidgetAppearanceConfig = getConfig(context),
    ): RemoteViews {
        val rv = RemoteViews(context.packageName, R.layout.widget_starhelm_section)
        rv.setTextViewText(R.id.widget_section_title, title)
        rv.setTextViewTextSize(R.id.widget_section_title, TypedValue.COMPLEX_UNIT_SP, (cfg.dueSp() - 1.5f).coerceAtLeast(10.5f) * scaleComp)
        rv.setTextColor(
            R.id.widget_section_title,
            if (isOverdue) Color.parseColor("#FF6B65") else cfg.mutedTextColor()
        )
        return rv
    }

    fun checkboxResForPriority(priority: Int): Int {
        return when {
            priority >= 5 -> R.drawable.widget_cb_p5
            priority >= 3 -> R.drawable.widget_cb_p3
            priority >= 1 -> R.drawable.widget_cb_p1
            else -> R.drawable.widget_cb_p0
        }
    }

    fun shouldShowHostBadges(items: List<WidgetTaskItem>): Boolean {
        val hosts = HashSet<String>(4)
        for (it in items) {
            val h = it.ownerHostName.ifBlank { it.targetHostName }.trim()
            if (h.isNotBlank()) {
                hosts.add(h)
                if (hosts.size > 1) return true
            }
        }
        return false
    }

    fun buildItemRemoteViews(
        context: Context,
        item: WidgetTaskItem,
        view: String = "today",
        scaleComp: Float = 1f,
        cfg: WidgetAppearanceConfig = getConfig(context),
        showHostBadge: Boolean = false,
    ): RemoteViews {
        val rv = RemoteViews(context.packageName, R.layout.widget_starhelm_item)
        val displayTitle = if (item.pinned) "★ \${item.title}" else item.title
        rv.setTextViewText(R.id.widget_item_title, displayTitle)
        rv.setTextColor(R.id.widget_item_title, cfg.primaryTextColor())
        rv.setTextViewTextSize(R.id.widget_item_title, TypedValue.COMPLEX_UNIT_SP, cfg.titleSp() * scaleComp)

        val baseRightText = when {
            item.spanLabel.isNotBlank() -> item.spanLabel
            item.overdue && item.dueLabel.isNotBlank() -> "逾期 \${item.dueLabel}"
            item.dueLabel.isNotBlank() -> item.dueLabel
            item.status == "needs_me" -> "需处理"
            item.status == "running" -> "执行中"
            item.status == "review" -> "待验收"
            item.status == "shelved" -> "已搁置"
            else -> ""
        }
        val rawHost = item.ownerHostName.ifBlank { item.targetHostName }.trim()
        val hostLabel = if (showHostBadge && rawHost.isNotBlank()) {
            if (rawHost.length > 6) rawHost.take(5) + "…" else rawHost
        } else ""
        if (hostLabel.isNotBlank()) {
            rv.setTextViewText(R.id.widget_item_host, hostLabel)
            rv.setTextViewTextSize(R.id.widget_item_host, TypedValue.COMPLEX_UNIT_SP, (cfg.dueSp() - 2.5f).coerceAtLeast(10f) * scaleComp)
            rv.setTextColor(
                R.id.widget_item_host,
                if (cfg.isLight()) Color.parseColor("#64748B") else Color.parseColor("#9CA3AF")
            )
            rv.setInt(
                R.id.widget_item_host,
                "setBackgroundResource",
                if (cfg.isLight()) R.drawable.widget_host_pill_light else R.drawable.widget_host_pill_dark
            )
            rv.setViewVisibility(R.id.widget_item_host, View.VISIBLE)
        } else {
            rv.setViewVisibility(R.id.widget_item_host, View.GONE)
        }

        val shownDue = if (cfg.showDueDate) baseRightText else ""
        rv.setTextViewText(R.id.widget_item_due, shownDue)
        rv.setTextViewTextSize(R.id.widget_item_due, TypedValue.COMPLEX_UNIT_SP, (cfg.dueSp() - 0.5f).coerceAtLeast(11f) * scaleComp)
        rv.setViewVisibility(R.id.widget_item_due, if (shownDue.isNotBlank()) View.VISIBLE else View.GONE)
        val dueColor = when {
            shownDue.isNotBlank() && item.overdue -> Color.parseColor("#FF6B65")
            shownDue.isNotBlank() && item.dueLabel.isBlank() && item.status == "running" -> Color.parseColor("#22C55E")
            shownDue.isNotBlank() && item.spanLabel.isNotBlank() -> if (cfg.isLight()) Color.parseColor("#4F46E5") else Color.parseColor("#A5B4FC")
            else -> cfg.mutedTextColor()
        }
        rv.setTextColor(R.id.widget_item_due, dueColor)
        rv.setImageViewResource(R.id.widget_item_cb, checkboxResForPriority(item.priority))

        val openFill = Intent().apply {
            putExtra(StarHelmWidgetProvider.EXTRA_ITEM_ACTION, "open")
            putExtra(StarHelmWidgetProvider.EXTRA_TASK_ID, item.id)
            putExtra(StarHelmWidgetProvider.EXTRA_LIST_SOURCE, view)
        }
        rv.setOnClickFillInIntent(R.id.widget_item_root, openFill)
        rv.setOnClickFillInIntent(R.id.widget_item_title, openFill)
        rv.setOnClickFillInIntent(R.id.widget_item_host, openFill)
        rv.setOnClickFillInIntent(R.id.widget_item_due, openFill)

        val toggleFill = Intent().apply {
            putExtra(StarHelmWidgetProvider.EXTRA_ITEM_ACTION, "toggle")
            putExtra(StarHelmWidgetProvider.EXTRA_TASK_ID, item.id)
        }
        rv.setOnClickFillInIntent(R.id.widget_item_cb, toggleFill)
        return rv
    }

    private fun newActionId(prefix: String): String =
        "\${prefix}_\${System.currentTimeMillis()}_\${(1000..9999).random()}"

    @Synchronized
    fun markTaskCompletedOffline(context: Context, taskId: String) {
        if (taskId.isBlank()) return
        val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        val raw = prefs.getString(KEY_TASKS, "[]") ?: "[]"
        var taskSyncKey = ""
        var nextTasksJson: String? = null
        try {
            val arr = extractTasksArray(raw)
            val next = JSONArray()
            for (i in 0 until arr.length()) {
                val obj = arr.optJSONObject(i) ?: continue
                if (obj.optString("id") == taskId) {
                    taskSyncKey = obj.optString("syncKey", "")
                    obj.put("status", "done")
                }
                next.put(obj)
            }
            nextTasksJson = next.toString()
        } catch (_: Exception) {
        }
        val nextRecentJson = buildRecentCompletedJsonLocked(prefs, taskId, taskSyncKey)

        val pendRaw = prefs.getString(KEY_PENDING, "[]") ?: "[]"
        var nextPendingJson: String? = null
        try {
            val pend = JSONArray(pendRaw)
            val nextPend = JSONArray()
            var exists = false
            for (i in 0 until pend.length()) {
                val obj = pend.optJSONObject(i) ?: continue
                if (obj.optString("taskId") == taskId && obj.optString("action") == "reopen") {
                    continue
                }
                if (obj.optString("taskId") == taskId && obj.optString("action") == "complete") {
                    exists = true
                }
                nextPend.put(obj)
            }
            if (!exists) {
                val act = JSONObject()
                act.put("id", newActionId("cmp"))
                act.put("taskId", taskId)
                if (taskSyncKey.isNotBlank()) act.put("syncKey", taskSyncKey)
                act.put("action", "complete")
                act.put("at", System.currentTimeMillis())
                nextPend.put(act)
            }
            nextPendingJson = nextPend.toString()
        } catch (_: Exception) {
        }

        // Coalesce KEY_TASKS, KEY_RECENT_COMPLETED, and KEY_PENDING into 1 async apply() instead of 3 sync fsyncs!
        invalidateSnapshotCache()
        val editor = prefs.edit().putString(KEY_RECENT_COMPLETED, nextRecentJson)
        if (nextTasksJson != null) editor.putString(KEY_TASKS, nextTasksJson)
        if (nextPendingJson != null) editor.putString(KEY_PENDING, nextPendingJson)
        editor.apply()
    }

    @Synchronized
    fun undoOrReopenTaskOffline(context: Context, taskId: String, restoreStatus: String = "inbox") {
        if (taskId.isBlank()) return
        val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        var taskSyncKey = ""
        var nextTasksJson: String? = null
        try {
            val arr = extractTasksArray(prefs.getString(KEY_TASKS, "[]") ?: "[]")
            val next = JSONArray()
            for (i in 0 until arr.length()) {
                val obj = arr.optJSONObject(i) ?: continue
                if (obj.optString("id") == taskId) {
                    taskSyncKey = obj.optString("syncKey", "")
                    obj.put("status", restoreStatus.ifBlank { "inbox" })
                }
                next.put(obj)
            }
            nextTasksJson = next.toString()
        } catch (_: Exception) {
        }
        val clearedRecentJson = buildClearedRecentCompletedJsonLocked(prefs, taskId, taskSyncKey)
        var nextPendingJson: String? = null
        try {
            val pend = JSONArray(prefs.getString(KEY_PENDING, "[]") ?: "[]")
            val kept = JSONArray()
            var removedPendingComplete = false
            for (i in 0 until pend.length()) {
                val obj = pend.optJSONObject(i) ?: continue
                if (obj.optString("taskId") == taskId && obj.optString("action") == "complete") {
                    removedPendingComplete = true
                    continue
                }
                kept.put(obj)
            }
            if (!removedPendingComplete) {
                val act = JSONObject()
                act.put("id", newActionId("reopen"))
                act.put("taskId", taskId)
                if (taskSyncKey.isNotBlank()) act.put("syncKey", taskSyncKey)
                act.put("action", "reopen")
                act.put("at", System.currentTimeMillis())
                kept.put(act)
            }
            nextPendingJson = kept.toString()
        } catch (_: Exception) {
        }
        invalidateSnapshotCache()
        val editor = prefs.edit()
        if (nextTasksJson != null) editor.putString(KEY_TASKS, nextTasksJson)
        if (clearedRecentJson != null) editor.putString(KEY_RECENT_COMPLETED, clearedRecentJson)
        if (nextPendingJson != null) editor.putString(KEY_PENDING, nextPendingJson)
        editor.apply()
    }

    @Synchronized
    fun postponeOverdueOffline(context: Context): Int {
        val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        val now = Calendar.getInstance()
        val todayYmd = formatYmd(now.get(Calendar.YEAR), now.get(Calendar.MONTH), now.get(Calendar.DAY_OF_MONTH))
        var moved = 0
        val editor = prefs.edit()
        try {
            val arr = extractTasksArray(prefs.getString(KEY_TASKS, "[]") ?: "[]")
            val next = JSONArray()
            for (i in 0 until arr.length()) {
                val obj = arr.optJSONObject(i) ?: continue
                val status = obj.optString("status", "inbox")
                val active = status != "done" && status != "cancelled" && status != "archived" && status != "shelved"
                if (active && obj.optBoolean("overdue", false)) {
                    val clock = extractClockTime(obj.optString("dueAt", ""))
                    val nextDue = if (clock.isNotBlank()) "\$todayYmd \$clock" else todayYmd
                    val curStart = obj.optString("startAt", "")
                    val nextStart = if (curStart.isNotBlank() && extractYmd(curStart) > todayYmd) todayYmd else curStart
                    applyScheduleFields(obj, nextStart, nextDue)
                    moved++
                }
                next.put(obj)
            }
            editor.putString(KEY_TASKS, next.toString())
        } catch (_: Exception) {
        }
        if (moved > 0) {
            try {
                val pend = JSONArray(prefs.getString(KEY_PENDING, "[]") ?: "[]")
                var exists = false
                for (i in 0 until pend.length()) {
                    val obj = pend.optJSONObject(i) ?: continue
                    if (obj.optString("action") == "postpone_overdue") {
                        exists = true
                        break
                    }
                }
                if (!exists) {
                    val act = JSONObject()
                    act.put("id", newActionId("postpone"))
                    act.put("taskId", "__all__")
                    act.put("action", "postpone_overdue")
                    act.put("at", System.currentTimeMillis())
                    pend.put(act)
                    editor.putString(KEY_PENDING, pend.toString())
                }
            } catch (_: Exception) {
            }
        }
        invalidateSnapshotCache()
        editor.apply()
        return moved
    }

    @Synchronized
    fun editTaskOffline(
        context: Context,
        taskId: String,
        title: String? = null,
        description: String? = null,
        startAt: String? = null,
        due: String? = null,
        priority: Int? = null,
    ): WidgetTaskItem? {
        if (taskId.isBlank()) return null
        val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        var updatedItem: WidgetTaskItem? = null
        var taskSyncKey = ""
        val editor = prefs.edit()
        try {
            val arr = extractTasksArray(prefs.getString(KEY_TASKS, "[]") ?: "[]")
            val next = JSONArray()
            for (i in 0 until arr.length()) {
                val obj = arr.optJSONObject(i) ?: continue
                if (obj.optString("id") == taskId) {
                    taskSyncKey = obj.optString("syncKey", "")
                    if (title != null) obj.put("title", title)
                    if (description != null) obj.put("description", description)
                    if (priority != null) obj.put("priority", priority)
                    val nextStart = startAt ?: obj.optString("startAt", "")
                    val nextDue = due ?: obj.optString("dueAt", obj.optString("dueYmd", ""))
                    if (startAt != null || due != null) {
                        applyScheduleFields(obj, nextStart, nextDue)
                    }
                    updatedItem = parseTaskObject(obj)
                }
                next.put(obj)
            }
            editor.putString(KEY_TASKS, next.toString())
        } catch (_: Exception) {
        }

        if (taskId.startsWith("widget_")) {
            try {
                val creates = JSONArray(prefs.getString(KEY_PENDING_CREATES, "[]") ?: "[]")
                for (i in 0 until creates.length()) {
                    val c = creates.optJSONObject(i) ?: continue
                    if (c.optString("id") == taskId) {
                        if (title != null) c.put("title", title)
                        if (description != null) c.put("description", description)
                        if (startAt != null) c.put("startAt", startAt)
                        if (due != null) c.put("due", due)
                        if (priority != null) c.put("priority", priority)
                        break
                    }
                }
                editor.putString(KEY_PENDING_CREATES, creates.toString())
            } catch (_: Exception) {
            }
            invalidateSnapshotCache()
            editor.apply()
            return updatedItem
        }

        try {
            val pend = JSONArray(prefs.getString(KEY_PENDING, "[]") ?: "[]")
            var merged = false
            for (i in 0 until pend.length()) {
                val obj = pend.optJSONObject(i) ?: continue
                if (obj.optString("taskId") == taskId && obj.optString("action") == "edit_task") {
                    val p = obj.optJSONObject("payload") ?: JSONObject()
                    if (title != null) p.put("title", title)
                    if (description != null) p.put("description", description)
                    if (startAt != null) p.put("startAt", startAt)
                    if (due != null) p.put("due", due)
                    if (priority != null) p.put("priority", priority)
                    obj.put("payload", p)
                    obj.put("at", System.currentTimeMillis())
                    merged = true
                    break
                }
            }
            if (!merged) {
                val p = JSONObject()
                if (title != null) p.put("title", title)
                if (description != null) p.put("description", description)
                if (startAt != null) p.put("startAt", startAt)
                if (due != null) p.put("due", due)
                if (priority != null) p.put("priority", priority)
                val act = JSONObject()
                act.put("id", newActionId("edit"))
                act.put("taskId", taskId)
                if (taskSyncKey.isNotBlank()) act.put("syncKey", taskSyncKey)
                act.put("action", "edit_task")
                act.put("at", System.currentTimeMillis())
                act.put("payload", p)
                pend.put(act)
            }
            editor.putString(KEY_PENDING, pend.toString())
        } catch (_: Exception) {
        }
        invalidateSnapshotCache()
        editor.apply()
        return updatedItem
    }

    @Synchronized
    fun togglePinTaskOffline(context: Context, taskId: String): Boolean {
        if (taskId.isBlank()) return false
        val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        var nextPinned = false
        var taskSyncKey = ""
        val editor = prefs.edit()
        try {
            val arr = extractTasksArray(prefs.getString(KEY_TASKS, "[]") ?: "[]")
            val next = JSONArray()
            for (i in 0 until arr.length()) {
                val obj = arr.optJSONObject(i) ?: continue
                if (obj.optString("id") == taskId) {
                    taskSyncKey = obj.optString("syncKey", "")
                    nextPinned = !obj.optBoolean("pinned", false)
                    obj.put("pinned", nextPinned)
                }
                next.put(obj)
            }
            editor.putString(KEY_TASKS, next.toString())
        } catch (_: Exception) {
        }
        try {
            val pend = JSONArray(prefs.getString(KEY_PENDING, "[]") ?: "[]")
            val kept = JSONArray()
            var cancelled = false
            for (i in 0 until pend.length()) {
                val obj = pend.optJSONObject(i) ?: continue
                if (!cancelled && obj.optString("taskId") == taskId && obj.optString("action") == "toggle_pin") {
                    cancelled = true
                    continue
                }
                kept.put(obj)
            }
            if (!cancelled) {
                val act = JSONObject()
                act.put("id", newActionId("pin"))
                act.put("taskId", taskId)
                if (taskSyncKey.isNotBlank()) act.put("syncKey", taskSyncKey)
                act.put("action", "toggle_pin")
                act.put("at", System.currentTimeMillis())
                kept.put(act)
            }
            editor.putString(KEY_PENDING, kept.toString())
        } catch (_: Exception) {
        }
        invalidateSnapshotCache()
        editor.apply()
        return nextPinned
    }

    @Synchronized
    fun shelveTaskOffline(context: Context, taskId: String, reason: String = "小组件搁置") {
        if (taskId.isBlank()) return
        val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        var taskSyncKey = ""
        val editor = prefs.edit()
        try {
            val arr = extractTasksArray(prefs.getString(KEY_TASKS, "[]") ?: "[]")
            val next = JSONArray()
            for (i in 0 until arr.length()) {
                val obj = arr.optJSONObject(i) ?: continue
                if (obj.optString("id") == taskId) {
                    taskSyncKey = obj.optString("syncKey", "")
                    obj.put("status", "shelved")
                }
                next.put(obj)
            }
            editor.putString(KEY_TASKS, next.toString())
        } catch (_: Exception) {
        }
        try {
            val pend = JSONArray(prefs.getString(KEY_PENDING, "[]") ?: "[]")
            val act = JSONObject()
            act.put("id", newActionId("shelve"))
            act.put("taskId", taskId)
            if (taskSyncKey.isNotBlank()) act.put("syncKey", taskSyncKey)
            act.put("action", "shelve")
            act.put("at", System.currentTimeMillis())
            act.put("payload", JSONObject().put("reason", reason))
            pend.put(act)
            editor.putString(KEY_PENDING, pend.toString())
        } catch (_: Exception) {
        }
        invalidateSnapshotCache()
        editor.apply()
    }

    @Synchronized
    fun dispatchTaskOffline(context: Context, taskId: String, stationId: String = "", targetHostId: String = "") {
        if (taskId.isBlank()) return
        val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        var taskSyncKey = ""
        val editor = prefs.edit()
        try {
            val arr = extractTasksArray(prefs.getString(KEY_TASKS, "[]") ?: "[]")
            val next = JSONArray()
            for (i in 0 until arr.length()) {
                val obj = arr.optJSONObject(i) ?: continue
                if (obj.optString("id") == taskId) {
                    taskSyncKey = obj.optString("syncKey", "")
                    obj.put("status", "queued")
                    if (stationId.isNotBlank()) obj.put("stationId", stationId)
                }
                next.put(obj)
            }
            editor.putString(KEY_TASKS, next.toString())
        } catch (_: Exception) {
        }
        if (taskId.startsWith("widget_")) {
            try {
                val creates = JSONArray(prefs.getString(KEY_PENDING_CREATES, "[]") ?: "[]")
                for (i in 0 until creates.length()) {
                    val c = creates.optJSONObject(i) ?: continue
                    if (c.optString("id") == taskId) {
                        c.put("dispatchAfter", true)
                        if (stationId.isNotBlank()) c.put("stationId", stationId)
                        if (targetHostId.isNotBlank()) c.put("targetHostId", targetHostId)
                        break
                    }
                }
                editor.putString(KEY_PENDING_CREATES, creates.toString())
            } catch (_: Exception) {
            }
            invalidateSnapshotCache()
            editor.apply()
            return
        }
        try {
            val pend = JSONArray(prefs.getString(KEY_PENDING, "[]") ?: "[]")
            val act = JSONObject()
            act.put("id", newActionId("disp"))
            act.put("taskId", taskId)
            if (taskSyncKey.isNotBlank()) act.put("syncKey", taskSyncKey)
            act.put("action", "dispatch")
            if (stationId.isNotBlank()) act.put("stationId", stationId)
            if (targetHostId.isNotBlank()) act.put("targetHostId", targetHostId)
            act.put("at", System.currentTimeMillis())
            pend.put(act)
            editor.putString(KEY_PENDING, pend.toString())
        } catch (_: Exception) {
        }
        invalidateSnapshotCache()
        editor.apply()
    }

    @Synchronized
    fun getPendingActionsJson(context: Context): String {
        return context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getString(KEY_PENDING, "[]") ?: "[]"
    }

    @Synchronized
    fun removePendingActions(context: Context, keysJson: String) {
        val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        try {
            val idsArr = JSONArray(keysJson)
            val removeSet = HashSet<String>()
            for (i in 0 until idsArr.length()) {
                val id = idsArr.optString(i)
                if (id.isNotBlank()) removeSet.add(id)
            }
            if (removeSet.isEmpty()) return
            val pendArr = JSONArray(prefs.getString(KEY_PENDING, "[]") ?: "[]")
            val kept = JSONArray()
            for (i in 0 until pendArr.length()) {
                val obj = pendArr.optJSONObject(i) ?: continue
                val entryId = obj.optString("id", "").trim()
                val tid = obj.optString("taskId", "").trim()
                val matched = if (entryId.isNotBlank()) {
                    removeSet.contains(entryId)
                } else {
                    tid.isNotBlank() && removeSet.contains(tid)
                }
                if (matched) {
                    continue
                }
                kept.put(obj)
            }
            invalidateSnapshotCache()
            prefs.edit().putString(KEY_PENDING, kept.toString()).apply()
        } catch (_: Exception) {
        }
    }

    @Synchronized
    fun clearPendingActions(context: Context) {
        invalidateSnapshotCache()
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .edit()
            .putString(KEY_PENDING, "[]")
            .apply()
    }
}
`;

const WIDGET_ACTION_ACTIVITY_KT = `package dev.starhelm.mobile.widget

import android.app.Activity
import android.content.Intent
import android.net.Uri
import android.os.Bundle
import android.util.Log
import java.util.concurrent.Executors

/**
 * Transparent no-history trampoline Activity launched directly from AppWidget PendingIntent.getActivity
 * so Android 14/15/16 Background Activity Launch (BAL) hardening never blocks widget item taps.
 */
class StarHelmWidgetActionActivity : Activity() {
    companion object {
        private val actionExecutor = Executors.newSingleThreadExecutor()
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        val itemAction = intent?.getStringExtra(StarHelmWidgetProvider.EXTRA_ITEM_ACTION) ?: "open"
        val taskId = intent?.getStringExtra(StarHelmWidgetProvider.EXTRA_TASK_ID) ?: ""
        val listSource = intent?.getStringExtra(StarHelmWidgetProvider.EXTRA_LIST_SOURCE) ?: "widget"
        Log.i("StarHelmWidget", "ActionActivity action=$itemAction taskId=$taskId src=$listSource")
        if (itemAction == "toggle" && taskId.isNotBlank()) {
            val appCtx = applicationContext
            val bounds = intent?.sourceBounds
            val celebrateIntent = Intent(this, StarHelmWidgetCelebrateActivity::class.java).apply {
                if (bounds != null && !bounds.isEmpty) {
                    putExtra(StarHelmWidgetCelebrateActivity.EXTRA_ORIGIN_X, bounds.exactCenterX())
                    putExtra(StarHelmWidgetCelebrateActivity.EXTRA_ORIGIN_Y, bounds.exactCenterY())
                }
                putExtra(StarHelmWidgetCelebrateActivity.EXTRA_PLAY_FEEDBACK, true)
                flags = Intent.FLAG_ACTIVITY_NEW_TASK or
                    Intent.FLAG_ACTIVITY_SINGLE_TOP or
                    Intent.FLAG_ACTIVITY_NO_ANIMATION
            }
            try {
                startActivity(celebrateIntent)
                @Suppress("DEPRECATION")
                overridePendingTransition(0, 0)
            } catch (e: Exception) {
                Log.w("StarHelmWidget", "Failed to launch celebration overlay", e)
                StarHelmCelebrationFx.playSuccessFeedback(appCtx)
            }
            finish()
            @Suppress("DEPRECATION")
            overridePendingTransition(0, 0)
            actionExecutor.execute {
                try {
                    StarHelmWidgetStore.markTaskCompletedOffline(appCtx, taskId)
                    StarHelmWidgetStore.updateAllWidgetTypes(appCtx)
                    StarHelmWidgetSyncScheduler.triggerImmediate(appCtx, "widget_complete", force = true)
                } catch (e: Exception) {
                    Log.w("StarHelmWidget", "Background widget toggle failed for $taskId", e)
                }
            }
            return
        } else if (taskId.isNotBlank()) {
            // TickTick-aligned: show rich swipeable floating Task Detail overlay over Home Screen (NO jump to MainActivity!)
            val peekIntent = Intent(this, StarHelmWidgetTaskDetailActivity::class.java).apply {
                putExtra(StarHelmWidgetProvider.EXTRA_TASK_ID, taskId)
                putExtra(StarHelmWidgetProvider.EXTRA_LIST_SOURCE, listSource)
                flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP
            }
            try {
                startActivity(peekIntent)
            } catch (e: Exception) {
                Log.e("StarHelmWidget", "Failed to open task quick-peek $taskId", e)
            }
        }
        finish()
        @Suppress("DEPRECATION")
        overridePendingTransition(0, 0)
    }
}
`;

const WIDGET_PROVIDER_KT = `package dev.starhelm.mobile.widget

import android.app.PendingIntent
import android.appwidget.AppWidgetManager
import android.appwidget.AppWidgetProvider
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.graphics.Color
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.util.Log
import android.util.TypedValue
import android.view.View
import android.widget.RemoteViews
import android.widget.Toast
import dev.starhelm.mobile.R

class StarHelmWidgetProvider : AppWidgetProvider() {

    companion object {
        private const val TAG = "StarHelmWidget"
        const val ACTION_SWITCH_VIEW = "dev.starhelm.mobile.widget.ACTION_SWITCH_VIEW"
        const val ACTION_SET_STATUS = "dev.starhelm.mobile.widget.ACTION_SET_STATUS"
        const val ACTION_POSTPONE_OVERDUE = "dev.starhelm.mobile.widget.ACTION_POSTPONE_OVERDUE"
        const val EXTRA_STATUS = "status_filter"
        const val EXTRA_ITEM_ACTION = "item_action"
        const val EXTRA_TASK_ID = "task_id"
        const val EXTRA_LIST_SOURCE = "list_source"

        fun updateAllWidgets(context: Context) {
            try {
                val mgr = AppWidgetManager.getInstance(context)
                val cn = ComponentName(context, StarHelmWidgetProvider::class.java)
                val ids = mgr.getAppWidgetIds(cn)
                if (ids.isEmpty()) return
                for (id in ids) {
                    updateAppWidget(context, mgr, id)
                }
                if (Build.VERSION.SDK_INT < Build.VERSION_CODES.S) {
                    @Suppress("DEPRECATION")
                    mgr.notifyAppWidgetViewDataChanged(ids, R.id.widget_list)
                }
            } catch (e: Exception) {
                Log.e(TAG, "updateAllWidgets failed", e)
            }
        }

        internal fun mutableFlags(): Int {
            return if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_MUTABLE
            } else {
                PendingIntent.FLAG_UPDATE_CURRENT
            }
        }

        internal fun immutableFlags(): Int {
            return if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.M) {
                PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
            } else {
                PendingIntent.FLAG_UPDATE_CURRENT
            }
        }

        internal fun mainActivityIntent(context: Context, uriString: String): Intent {
            return Intent(Intent.ACTION_VIEW, Uri.parse(uriString)).apply {
                setClassName(context.packageName, "\${context.packageName}.MainActivity")
                flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP or Intent.FLAG_ACTIVITY_SINGLE_TOP
            }
        }

        internal fun quickAddIntent(context: Context, presetDue: String = ""): Intent {
            return Intent(context, StarHelmWidgetQuickAddActivity::class.java).apply {
                if (presetDue.isNotBlank()) {
                    putExtra(StarHelmWidgetQuickAddActivity.EXTRA_PRESET_DUE, presetDue)
                }
                flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP
            }
        }

        internal fun calendarPopupIntent(context: Context): Intent {
            return Intent(context, StarHelmWidgetCalendarPopupActivity::class.java).apply {
                flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP
            }
        }

        internal fun settingsIntent(context: Context, appWidgetId: Int = AppWidgetManager.INVALID_APPWIDGET_ID): Intent {
            return Intent(context, StarHelmWidgetConfigActivity::class.java).apply {
                if (appWidgetId != AppWidgetManager.INVALID_APPWIDGET_ID) {
                    putExtra(AppWidgetManager.EXTRA_APPWIDGET_ID, appWidgetId)
                }
                flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP
            }
        }

        internal fun viewPickerIntent(context: Context): Intent {
            return Intent(context, StarHelmWidgetViewPickerActivity::class.java).apply {
                flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP
            }
        }

        internal fun searchIntent(context: Context): Intent {
            return Intent(context, StarHelmWidgetSearchActivity::class.java).apply {
                flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP
            }
        }

        private fun bindStatusPill(
            context: Context,
            views: RemoteViews,
            cfg: WidgetAppearanceConfig,
            scaleComp: Float,
            viewId: Int,
            statusKey: String,
            label: String,
            count: Int,
            curStatus: String,
            reqCode: Int,
            alwaysShow: Boolean = false,
        ) {
            val active = curStatus == statusKey
            if (!alwaysShow && count == 0 && !active) {
                views.setViewVisibility(viewId, View.GONE)
                return
            }
            views.setViewVisibility(viewId, View.VISIBLE)
            val txt = if (count > 0) "\$label \$count" else label
            views.setTextViewText(viewId, txt)
            views.setInt(viewId, "setBackgroundResource", if (active) R.drawable.widget_pill_active else cfg.pillInactiveBg())
            val activeTxt = if (cfg.isLight()) Color.parseColor("#2563EB") else Color.parseColor("#7BB4FF")
            views.setTextColor(viewId, if (active) activeTxt else cfg.secondaryTextColor())
            views.setTextViewTextSize(viewId, TypedValue.COMPLEX_UNIT_SP, (cfg.pillSp() - 0.5f) * scaleComp)
            val intent = Intent(context, StarHelmWidgetProvider::class.java).apply {
                action = ACTION_SET_STATUS
                putExtra(EXTRA_STATUS, statusKey)
            }
            views.setOnClickPendingIntent(viewId, PendingIntent.getBroadcast(context, reqCode, intent, immutableFlags()))
        }

        fun updateAppWidget(context: Context, mgr: AppWidgetManager, appWidgetId: Int) {
            try {
                val cfg = StarHelmWidgetStore.getConfig(context)
                val comp = StarHelmWidgetStore.launcherScaleCompensation(mgr, appWidgetId)
                val views = RemoteViews(context.packageName, R.layout.widget_starhelm)
                StarHelmWidgetStore.applyBackground(views, cfg, false)

                val curView = StarHelmWidgetStore.getCurrentView(context)
                val curStatus = StarHelmWidgetStore.getStatusFilter(context)
                val counts = StarHelmWidgetStore.countByStatusForView(context, curView)
                val items = StarHelmWidgetStore.loadFilteredItems(context, curView, curStatus, 50)
                val overdueCount = counts["overdue"] ?: 0

                views.setTextViewText(
                    R.id.widget_view_title,
                    "\${StarHelmWidgetStore.viewDisplayLabel(curView)} · \${items.size}"
                )
                views.setTextColor(R.id.widget_view_title, cfg.primaryTextColor())
                views.setTextViewTextSize(R.id.widget_view_title, TypedValue.COMPLEX_UNIT_SP, cfg.headerSp() * comp)
                views.setImageViewResource(R.id.widget_view_chevron, cfg.iconChevron())
                views.setImageViewResource(R.id.widget_btn_search, cfg.iconSearch())
                views.setImageViewResource(R.id.widget_btn_calendar, cfg.iconCalendar())
                views.setImageViewResource(R.id.widget_btn_add, cfg.iconAdd())
                views.setImageViewResource(R.id.widget_btn_settings, cfg.iconSettings())
                views.setTextViewText(R.id.widget_empty, StarHelmWidgetStore.emptyMessageForView(curView))
                views.setTextColor(R.id.widget_empty, cfg.mutedTextColor())
                views.setTextViewTextSize(R.id.widget_empty, TypedValue.COMPLEX_UNIT_SP, cfg.calSubSp() * comp)
                views.setViewVisibility(R.id.widget_status_strip, if (cfg.showStatusBar) View.VISIBLE else View.GONE)

                // 1-Tap Overdue Postpone pill in header
                if (overdueCount > 0) {
                    views.setViewVisibility(R.id.widget_btn_postpone, View.VISIBLE)
                    views.setTextViewText(R.id.widget_btn_postpone, "顺延 \$overdueCount")
                    val postponePi = PendingIntent.getBroadcast(
                        context,
                        108,
                        Intent(context, StarHelmWidgetProvider::class.java).apply { action = ACTION_POSTPONE_OVERDUE },
                        immutableFlags()
                    )
                    views.setOnClickPendingIntent(R.id.widget_btn_postpone, postponePi)
                } else {
                    views.setViewVisibility(R.id.widget_btn_postpone, View.GONE)
                }

                // Quick Search icon -> Floating translucent Search overlay
                views.setOnClickPendingIntent(
                    R.id.widget_btn_search,
                    PendingIntent.getActivity(context, 107, searchIntent(context), immutableFlags())
                )

                // Time scope switcher header click -> Floating Dropdown Popover (1-tap jump to 今天/明天/最近7天/所有!)
                val pickerPi = PendingIntent.getActivity(
                    context,
                    101,
                    viewPickerIntent(context),
                    immutableFlags()
                )
                views.setOnClickPendingIntent(R.id.widget_view_switcher, pickerPi)
                views.setOnClickPendingIntent(R.id.widget_view_title, pickerPi)
                views.setOnClickPendingIntent(R.id.widget_view_chevron, pickerPi)

                // Status filter strip clicks with live counts & auto-hide-zero secondary pills
                bindStatusPill(context, views, cfg, comp, R.id.widget_st_all, "all", "全部", counts["all"] ?: 0, curStatus, 120, alwaysShow = true)
                bindStatusPill(context, views, cfg, comp, R.id.widget_st_inbox, "inbox", "待派发", counts["inbox"] ?: 0, curStatus, 121)
                bindStatusPill(context, views, cfg, comp, R.id.widget_st_running, "running", "执行中", counts["running"] ?: 0, curStatus, 122)
                bindStatusPill(context, views, cfg, comp, R.id.widget_st_review, "review", "待验收", counts["review"] ?: 0, curStatus, 123)
                bindStatusPill(context, views, cfg, comp, R.id.widget_st_other, "other", "其他", counts["other"] ?: 0, curStatus, 124)
                bindStatusPill(context, views, cfg, comp, R.id.widget_st_shelved, "shelved", "已搁置", counts["shelved"] ?: 0, curStatus, 125)

                // Calendar button -> Floating translucent Monthly Calendar overlay (NO MainActivity jump!)
                val calPi = PendingIntent.getActivity(
                    context,
                    105,
                    calendarPopupIntent(context),
                    immutableFlags()
                )
                views.setOnClickPendingIntent(R.id.widget_btn_calendar, calPi)

                // Quick-add (+) -> Floating translucent Quick-Add dialog over Home Screen (NO MainActivity jump!)
                val addPi = PendingIntent.getActivity(
                    context,
                    102,
                    quickAddIntent(context),
                    immutableFlags()
                )
                views.setOnClickPendingIntent(R.id.widget_btn_add, addPi)
                views.setOnClickPendingIntent(R.id.widget_empty, addPi)

                // Settings gear -> TickTick-style Widget Settings Activity (spacer left inert to prevent accidental taps)
                val settingsPi = PendingIntent.getActivity(
                    context,
                    10000 + appWidgetId,
                    settingsIntent(context, appWidgetId),
                    immutableFlags()
                )
                views.setOnClickPendingIntent(R.id.widget_btn_settings, settingsPi)

                if (items.isEmpty()) {
                    views.setViewVisibility(R.id.widget_list, View.GONE)
                    views.setViewVisibility(R.id.widget_empty, View.VISIBLE)
                } else {
                    views.setViewVisibility(R.id.widget_list, View.VISIBLE)
                    views.setViewVisibility(R.id.widget_empty, View.GONE)
                }

                val itemTemplate = Intent(context, StarHelmWidgetActionActivity::class.java).apply {
                    flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP
                }
                views.setPendingIntentTemplate(
                    R.id.widget_list,
                    PendingIntent.getActivity(context, 104, itemTemplate, mutableFlags())
                )

                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                    val showHost = StarHelmWidgetStore.shouldShowHostBadges(items)
                    val styleKey = "\${cfg.fontSize}_\${cfg.theme}_\${cfg.showDueDate}_\${(comp * 100).toInt()}_\$showHost"
                    val displayRows = StarHelmWidgetStore.buildDisplayRows(items, curView)
                    val builder = RemoteViews.RemoteCollectionItems.Builder()
                        .setHasStableIds(true)
                        .setViewTypeCount(2)
                    for (row in displayRows) {
                        if (row.isSection) {
                            builder.addItem(
                                "sec_\${row.sectionTitle}_\$styleKey".hashCode().toLong(),
                                StarHelmWidgetStore.buildSectionRemoteViews(context, row.sectionTitle, row.isOverdueSection, comp, cfg)
                            )
                        } else if (row.task != null) {
                            builder.addItem(
                                "\${row.task.id}_\$styleKey".hashCode().toLong(),
                                StarHelmWidgetStore.buildItemRemoteViews(context, row.task, curView, comp, cfg, showHost)
                            )
                        }
                    }
                    views.setRemoteAdapter(R.id.widget_list, builder.build())
                } else {
                    val serviceIntent = Intent(context, StarHelmWidgetService::class.java).apply {
                        putExtra(AppWidgetManager.EXTRA_APPWIDGET_ID, appWidgetId)
                        data = Uri.parse(toUri(Intent.URI_INTENT_SCHEME))
                    }
                    @Suppress("DEPRECATION")
                    views.setRemoteAdapter(R.id.widget_list, serviceIntent)
                    views.setEmptyView(R.id.widget_list, R.id.widget_empty)
                }

                mgr.updateAppWidget(appWidgetId, views)
            } catch (e: Exception) {
                Log.e(TAG, "updateAppWidget id=$appWidgetId failed", e)
            }
        }
    }

    override fun onEnabled(context: Context) {
        super.onEnabled(context)
        StarHelmWidgetSyncScheduler.schedulePeriodic(context)
    }

    override fun onUpdate(context: Context, appWidgetManager: AppWidgetManager, appWidgetIds: IntArray) {
        for (appWidgetId in appWidgetIds) {
            updateAppWidget(context, appWidgetManager, appWidgetId)
        }
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.S) {
            @Suppress("DEPRECATION")
            appWidgetManager.notifyAppWidgetViewDataChanged(appWidgetIds, R.id.widget_list)
        }
        StarHelmWidgetSyncScheduler.schedulePeriodic(context)
        StarHelmWidgetSyncScheduler.triggerImmediate(context, "list_on_update", force = false)
    }

    override fun onAppWidgetOptionsChanged(context: Context, appWidgetManager: AppWidgetManager, appWidgetId: Int, newOptions: Bundle) {
        super.onAppWidgetOptionsChanged(context, appWidgetManager, appWidgetId, newOptions)
        updateAppWidget(context, appWidgetManager, appWidgetId)
    }

    override fun onReceive(context: Context, intent: Intent) {
        super.onReceive(context, intent)
        when (intent.action) {
            ACTION_SWITCH_VIEW -> {
                StarHelmWidgetStore.cycleView(context)
                updateAllWidgets(context)
            }
            ACTION_SET_STATUS -> {
                val st = intent.getStringExtra(EXTRA_STATUS) ?: "all"
                StarHelmWidgetStore.setStatusFilter(context, st)
                updateAllWidgets(context)
            }
            ACTION_POSTPONE_OVERDUE -> {
                val moved = StarHelmWidgetStore.postponeOverdueOffline(context)
                StarHelmWidgetStore.updateAllWidgetTypes(context)
                if (moved > 0) {
                    StarHelmWidgetSyncScheduler.triggerImmediate(context, "widget_postpone_overdue", force = true)
                    Toast.makeText(context, "已顺延 \$moved 项逾期任务至今天", Toast.LENGTH_SHORT).show()
                } else {
                    Toast.makeText(context, "当前无逾期任务", Toast.LENGTH_SHORT).show()
                }
            }
        }
    }
}
`;

const WIDGET_CALENDAR_PROVIDER_KT = `package dev.starhelm.mobile.widget

import android.app.PendingIntent
import android.appwidget.AppWidgetManager
import android.appwidget.AppWidgetProvider
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.graphics.Color
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.util.Log
import android.util.TypedValue
import android.view.View
import android.widget.RemoteViews
import android.widget.Toast
import dev.starhelm.mobile.R
import java.util.Calendar

class StarHelmCalendarWidgetProvider : AppWidgetProvider() {

    companion object {
        private const val TAG = "StarHelmCalWidget"
        const val ACTION_CAL_PREV = "dev.starhelm.mobile.widget.ACTION_CAL_PREV"
        const val ACTION_CAL_NEXT = "dev.starhelm.mobile.widget.ACTION_CAL_NEXT"
        const val ACTION_CAL_TODAY = "dev.starhelm.mobile.widget.ACTION_CAL_TODAY"
        const val ACTION_CAL_SELECT_DAY = "dev.starhelm.mobile.widget.ACTION_CAL_SELECT_DAY"
        const val ACTION_CAL_TOGGLE_WEEK = "dev.starhelm.mobile.widget.ACTION_CAL_TOGGLE_WEEK"
        const val ACTION_CAL_REFRESH = "dev.starhelm.mobile.widget.ACTION_CAL_REFRESH"
        const val EXTRA_YMD = "selected_ymd"

        private val WK_IDS = intArrayOf(
            R.id.cal_wk_0, R.id.cal_wk_1, R.id.cal_wk_2,
            R.id.cal_wk_3, R.id.cal_wk_4, R.id.cal_wk_5, R.id.cal_wk_6
        )
        private val ROW_IDS = intArrayOf(
            R.id.cal_row_0, R.id.cal_row_1, R.id.cal_row_2,
            R.id.cal_row_3, R.id.cal_row_4, R.id.cal_row_5
        )
        private val CELL_IDS = intArrayOf(
            R.id.cal_cell_0, R.id.cal_cell_1, R.id.cal_cell_2, R.id.cal_cell_3, R.id.cal_cell_4, R.id.cal_cell_5, R.id.cal_cell_6,
            R.id.cal_cell_7, R.id.cal_cell_8, R.id.cal_cell_9, R.id.cal_cell_10, R.id.cal_cell_11, R.id.cal_cell_12, R.id.cal_cell_13,
            R.id.cal_cell_14, R.id.cal_cell_15, R.id.cal_cell_16, R.id.cal_cell_17, R.id.cal_cell_18, R.id.cal_cell_19, R.id.cal_cell_20,
            R.id.cal_cell_21, R.id.cal_cell_22, R.id.cal_cell_23, R.id.cal_cell_24, R.id.cal_cell_25, R.id.cal_cell_26, R.id.cal_cell_27,
            R.id.cal_cell_28, R.id.cal_cell_29, R.id.cal_cell_30, R.id.cal_cell_31, R.id.cal_cell_32, R.id.cal_cell_33, R.id.cal_cell_34,
            R.id.cal_cell_35, R.id.cal_cell_36, R.id.cal_cell_37, R.id.cal_cell_38, R.id.cal_cell_39, R.id.cal_cell_40, R.id.cal_cell_41
        )
        private val DAY_IDS = intArrayOf(
            R.id.cal_day_0, R.id.cal_day_1, R.id.cal_day_2, R.id.cal_day_3, R.id.cal_day_4, R.id.cal_day_5, R.id.cal_day_6,
            R.id.cal_day_7, R.id.cal_day_8, R.id.cal_day_9, R.id.cal_day_10, R.id.cal_day_11, R.id.cal_day_12, R.id.cal_day_13,
            R.id.cal_day_14, R.id.cal_day_15, R.id.cal_day_16, R.id.cal_day_17, R.id.cal_day_18, R.id.cal_day_19, R.id.cal_day_20,
            R.id.cal_day_21, R.id.cal_day_22, R.id.cal_day_23, R.id.cal_day_24, R.id.cal_day_25, R.id.cal_day_26, R.id.cal_day_27,
            R.id.cal_day_28, R.id.cal_day_29, R.id.cal_day_30, R.id.cal_day_31, R.id.cal_day_32, R.id.cal_day_33, R.id.cal_day_34,
            R.id.cal_day_35, R.id.cal_day_36, R.id.cal_day_37, R.id.cal_day_38, R.id.cal_day_39, R.id.cal_day_40, R.id.cal_day_41
        )
        private val LUNAR_IDS = intArrayOf(
            R.id.cal_lunar_0, R.id.cal_lunar_1, R.id.cal_lunar_2, R.id.cal_lunar_3, R.id.cal_lunar_4, R.id.cal_lunar_5, R.id.cal_lunar_6,
            R.id.cal_lunar_7, R.id.cal_lunar_8, R.id.cal_lunar_9, R.id.cal_lunar_10, R.id.cal_lunar_11, R.id.cal_lunar_12, R.id.cal_lunar_13,
            R.id.cal_lunar_14, R.id.cal_lunar_15, R.id.cal_lunar_16, R.id.cal_lunar_17, R.id.cal_lunar_18, R.id.cal_lunar_19, R.id.cal_lunar_20,
            R.id.cal_lunar_21, R.id.cal_lunar_22, R.id.cal_lunar_23, R.id.cal_lunar_24, R.id.cal_lunar_25, R.id.cal_lunar_26, R.id.cal_lunar_27,
            R.id.cal_lunar_28, R.id.cal_lunar_29, R.id.cal_lunar_30, R.id.cal_lunar_31, R.id.cal_lunar_32, R.id.cal_lunar_33, R.id.cal_lunar_34,
            R.id.cal_lunar_35, R.id.cal_lunar_36, R.id.cal_lunar_37, R.id.cal_lunar_38, R.id.cal_lunar_39, R.id.cal_lunar_40, R.id.cal_lunar_41
        )
        private val TAG_IDS = intArrayOf(
            R.id.cal_tag_0, R.id.cal_tag_1, R.id.cal_tag_2, R.id.cal_tag_3, R.id.cal_tag_4, R.id.cal_tag_5, R.id.cal_tag_6,
            R.id.cal_tag_7, R.id.cal_tag_8, R.id.cal_tag_9, R.id.cal_tag_10, R.id.cal_tag_11, R.id.cal_tag_12, R.id.cal_tag_13,
            R.id.cal_tag_14, R.id.cal_tag_15, R.id.cal_tag_16, R.id.cal_tag_17, R.id.cal_tag_18, R.id.cal_tag_19, R.id.cal_tag_20,
            R.id.cal_tag_21, R.id.cal_tag_22, R.id.cal_tag_23, R.id.cal_tag_24, R.id.cal_tag_25, R.id.cal_tag_26, R.id.cal_tag_27,
            R.id.cal_tag_28, R.id.cal_tag_29, R.id.cal_tag_30, R.id.cal_tag_31, R.id.cal_tag_32, R.id.cal_tag_33, R.id.cal_tag_34,
            R.id.cal_tag_35, R.id.cal_tag_36, R.id.cal_tag_37, R.id.cal_tag_38, R.id.cal_tag_39, R.id.cal_tag_40, R.id.cal_tag_41
        )
        private val WEEKDAYS_CN = arrayOf("周日", "周一", "周二", "周三", "周四", "周五", "周六")

        fun updateAllWidgets(context: Context) {
            try {
                val mgr = AppWidgetManager.getInstance(context)
                val cn = ComponentName(context, StarHelmCalendarWidgetProvider::class.java)
                val ids = mgr.getAppWidgetIds(cn)
                if (ids.isEmpty()) return
                for (id in ids) {
                    updateAppWidget(context, mgr, id)
                }
                if (Build.VERSION.SDK_INT < Build.VERSION_CODES.S) {
                    @Suppress("DEPRECATION")
                    mgr.notifyAppWidgetViewDataChanged(ids, R.id.cal_agenda_list)
                }
            } catch (e: Exception) {
                Log.e(TAG, "updateAllWidgets failed", e)
            }
        }

        fun updateAppWidget(context: Context, mgr: AppWidgetManager, appWidgetId: Int) {
            try {
                StarHelmLunar.ensureHolidaysLoaded(context)
                val cfg = StarHelmWidgetStore.getConfig(context)
                val comp = StarHelmWidgetStore.launcherScaleCompensation(mgr, appWidgetId)
                val gridComp = (comp * 0.90f).coerceIn(1f, 1.24f)
                val views = RemoteViews(context.packageName, R.layout.widget_starhelm_calendar)
                StarHelmWidgetStore.applyBackground(views, cfg, false)

                val (year, month, selectedYmd) = StarHelmWidgetStore.getCalendarState(context)
                val now = Calendar.getInstance()
                val todayYmd = StarHelmWidgetStore.formatYmd(now.get(Calendar.YEAR), now.get(Calendar.MONTH), now.get(Calendar.DAY_OF_MONTH))

                val calAccentColor = if (cfg.isLight()) 0xFF2563EB.toInt() else 0xFF7BB4FF.toInt()
                views.setTextViewText(R.id.cal_month_title, "\${year}年\${month + 1}月")
                views.setTextColor(R.id.cal_month_title, cfg.primaryTextColor())
                views.setTextViewTextSize(R.id.cal_month_title, TypedValue.COMPLEX_UNIT_SP, (cfg.headerSp() - 1f) * comp)
                views.setTextViewTextSize(R.id.cal_btn_today, TypedValue.COMPLEX_UNIT_SP, cfg.calMetaSp() * gridComp)
                views.setTextColor(R.id.cal_btn_today, calAccentColor)
                views.setInt(R.id.cal_nav_pill, "setBackgroundResource", cfg.pillInactiveBg())
                views.setImageViewResource(R.id.cal_btn_prev, cfg.iconPrev())
                views.setImageViewResource(R.id.cal_btn_next, cfg.iconNext())
                views.setImageViewResource(R.id.cal_btn_refresh, cfg.iconRefresh())
                views.setInt(R.id.cal_btn_refresh, "setBackgroundResource", cfg.pillInactiveBg())
                views.setImageViewResource(R.id.cal_btn_add, cfg.iconAdd())
                views.setImageViewResource(R.id.cal_btn_settings, cfg.iconSettings())
                for (wkId in WK_IDS) {
                    views.setTextViewTextSize(wkId, TypedValue.COMPLEX_UNIT_SP, cfg.calMetaSp() * gridComp)
                    views.setTextColor(wkId, cfg.secondaryTextColor())
                }
                views.setTextColor(R.id.cal_agenda_title, cfg.primaryTextColor())
                views.setTextViewTextSize(R.id.cal_agenda_title, TypedValue.COMPLEX_UNIT_SP, cfg.calSubSp() * comp)
                views.setTextColor(R.id.cal_agenda_add, calAccentColor)
                views.setTextViewTextSize(R.id.cal_agenda_add, TypedValue.COMPLEX_UNIT_SP, (cfg.calSubSp() - 0.5f) * comp)
                views.setTextColor(R.id.cal_agenda_empty, cfg.mutedTextColor())
                views.setTextViewTextSize(R.id.cal_agenda_empty, TypedValue.COMPLEX_UNIT_SP, (cfg.calSubSp() - 0.5f) * comp)

                // Header clicks -> Floating Monthly Calendar Popup + Floating Quick-Add + Widget Settings (ZERO MainActivity jump!)
                views.setOnClickPendingIntent(
                    R.id.cal_month_title,
                    PendingIntent.getActivity(
                        context,
                        201,
                        StarHelmWidgetProvider.calendarPopupIntent(context),
                        StarHelmWidgetProvider.immutableFlags()
                    )
                )
                views.setOnClickPendingIntent(
                    R.id.cal_btn_settings,
                    PendingIntent.getActivity(
                        context,
                        20000 + appWidgetId,
                        StarHelmWidgetProvider.settingsIntent(context, appWidgetId),
                        StarHelmWidgetProvider.immutableFlags()
                    )
                )
                views.setOnClickPendingIntent(
                    R.id.cal_btn_prev,
                    PendingIntent.getBroadcast(
                        context,
                        202,
                        Intent(context, StarHelmCalendarWidgetProvider::class.java).apply { action = ACTION_CAL_PREV },
                        StarHelmWidgetProvider.immutableFlags()
                    )
                )
                views.setOnClickPendingIntent(
                    R.id.cal_btn_today,
                    PendingIntent.getBroadcast(
                        context,
                        203,
                        Intent(context, StarHelmCalendarWidgetProvider::class.java).apply { action = ACTION_CAL_TODAY },
                        StarHelmWidgetProvider.immutableFlags()
                    )
                )
                views.setOnClickPendingIntent(
                    R.id.cal_btn_next,
                    PendingIntent.getBroadcast(
                        context,
                        204,
                        Intent(context, StarHelmCalendarWidgetProvider::class.java).apply { action = ACTION_CAL_NEXT },
                        StarHelmWidgetProvider.immutableFlags()
                    )
                )

                val weekCollapsed = StarHelmWidgetStore.isCalendarWeekCollapsed(context)
                views.setTextViewText(R.id.cal_btn_week_toggle, if (weekCollapsed) "月" else "周")
                views.setTextViewTextSize(R.id.cal_btn_week_toggle, TypedValue.COMPLEX_UNIT_SP, cfg.calMetaSp() * gridComp)
                views.setTextColor(R.id.cal_btn_week_toggle, if (weekCollapsed) calAccentColor else cfg.secondaryTextColor())
                views.setInt(R.id.cal_btn_week_toggle, "setBackgroundResource", if (weekCollapsed) R.drawable.widget_pill_active else cfg.pillInactiveBg())
                views.setOnClickPendingIntent(
                    R.id.cal_btn_week_toggle,
                    PendingIntent.getBroadcast(
                        context,
                        208,
                        Intent(context, StarHelmCalendarWidgetProvider::class.java).apply { action = ACTION_CAL_TOGGLE_WEEK },
                        StarHelmWidgetProvider.immutableFlags()
                    )
                )
                views.setOnClickPendingIntent(
                    R.id.cal_btn_refresh,
                    PendingIntent.getBroadcast(
                        context,
                        209,
                        Intent(context, StarHelmCalendarWidgetProvider::class.java).apply { action = ACTION_CAL_REFRESH },
                        StarHelmWidgetProvider.immutableFlags()
                    )
                )

                val addForDayPi = PendingIntent.getActivity(
                    context,
                    205,
                    StarHelmWidgetProvider.quickAddIntent(context, selectedYmd),
                    StarHelmWidgetProvider.immutableFlags()
                )
                views.setOnClickPendingIntent(R.id.cal_btn_add, addForDayPi)
                views.setOnClickPendingIntent(R.id.cal_agenda_add, addForDayPi)
                views.setOnClickPendingIntent(R.id.cal_agenda_empty, addForDayPi)

                // O(1) snapshot date lookup per calendar cell instead of 42xN linear filter loops
                val firstCal = Calendar.getInstance().apply { set(year, month, 1) }
                val startWd = (firstCal.get(Calendar.DAY_OF_WEEK) + 5) % 7 // Mon=0 .. Sun=6
                val daysInMonth = firstCal.getActualMaximum(Calendar.DAY_OF_MONTH)
                val needSixRows = (startWd + daysInMonth) > 35

                val cursor = Calendar.getInstance().apply {
                    set(year, month, 1)
                    add(Calendar.DAY_OF_MONTH, -startWd)
                }

                val totalCells = if (needSixRows) 42 else 35
                var selectedRowIdx = 0
                for (i in 0 until totalCells) {
                    val cy = cursor.get(Calendar.YEAR)
                    val cm = cursor.get(Calendar.MONTH)
                    val cd = cursor.get(Calendar.DAY_OF_MONTH)
                    val cellYmd = StarHelmWidgetStore.formatYmd(cy, cm, cd)
                    val inMonth = (cm == month)
                    val isToday = (cellYmd == todayYmd)
                    val isSelected = (cellYmd == selectedYmd)
                    if (isSelected) selectedRowIdx = i / 7

                    views.setTextViewText(DAY_IDS[i], cd.toString())
                    views.setTextViewTextSize(DAY_IDS[i], TypedValue.COMPLEX_UNIT_SP, (cfg.calDaySp() - 0.5f) * gridComp)
                    views.setInt(
                        CELL_IDS[i],
                        "setBackgroundResource",
                        if (isSelected) R.drawable.widget_cal_cell_selected else cfg.calCellNormalBg()
                    )
                    views.setInt(
                        DAY_IDS[i],
                        "setBackgroundResource",
                        if (isToday) R.drawable.widget_today_circle else 0
                    )
                    views.setTextColor(
                        DAY_IDS[i],
                        when {
                            isToday -> Color.WHITE
                            inMonth -> cfg.primaryTextColor()
                            else -> if (cfg.isLight()) Color.parseColor("#9DA5B4") else Color.parseColor("#565E70")
                        }
                    )

                    // Lunar / Solar Term / Statutory 休/班 sub-label
                    val lInfo = StarHelmLunar.getDayInfo(cy, cm + 1, cd)
                    val lunarTxt = when (lInfo.statutory) {
                        "rest" -> if (lInfo.isFestivalOrTerm) "休·\${lInfo.subLabel.take(2)}" else "休"
                        "work" -> "班"
                        else -> lInfo.subLabel.take(3)
                    }
                    val lunarColor = when {
                        lInfo.statutory == "rest" -> if (cfg.isLight()) Color.parseColor("#059669") else Color.parseColor("#34D399")
                        lInfo.statutory == "work" -> if (cfg.isLight()) Color.parseColor("#D97706") else Color.parseColor("#FB923C")
                        lInfo.isFestivalOrTerm -> if (cfg.isLight()) Color.parseColor("#2563EB") else Color.parseColor("#7BB4FF")
                        !inMonth -> if (cfg.isLight()) Color.parseColor("#A9B2C2") else Color.parseColor("#4B5364")
                        else -> cfg.mutedTextColor()
                    }
                    views.setTextViewText(LUNAR_IDS[i], lunarTxt)
                    views.setTextColor(LUNAR_IDS[i], lunarColor)
                    views.setTextViewTextSize(LUNAR_IDS[i], TypedValue.COMPLEX_UNIT_SP, (9f * gridComp).coerceIn(8.5f, 11f))

                    // O(1) multi-day span aware lookup from ParsedWidgetSnapshot.byDateMap
                    val dayItems = StarHelmWidgetStore.loadItemsForDate(context, cellYmd)
                    if (dayItems.isNotEmpty()) {
                        val top = dayItems[0]
                        val isSpan = top.spanLabel.isNotBlank()
                        val tagBg = when {
                            top.priority >= 5 -> R.drawable.widget_tag_p5
                            top.priority >= 3 -> R.drawable.widget_tag_p3
                            isSpan -> R.drawable.widget_tag_span
                            else -> R.drawable.widget_tag_p1
                        }
                        val tagColor = if (cfg.isLight()) {
                            when {
                                top.priority >= 5 -> 0xFFB91C1C.toInt()
                                top.priority >= 3 -> 0xFFB45309.toInt()
                                isSpan -> 0xFF4338CA.toInt()
                                else -> 0xFF1D4ED8.toInt()
                            }
                        } else {
                            when {
                                top.priority >= 5 -> Color.parseColor("#FFD4D1")
                                top.priority >= 3 -> Color.parseColor("#FFF0BF")
                                isSpan -> Color.parseColor("#E0E7FF")
                                else -> Color.parseColor("#CFE2FF")
                            }
                        }
                        val tagTxt = when {
                            dayItems.size > 1 -> "\${dayItems.size}项"
                            isSpan -> "↔\${top.title.take(2)}"
                            else -> top.title.take(3)
                        }
                        views.setViewVisibility(TAG_IDS[i], View.VISIBLE)
                        views.setInt(TAG_IDS[i], "setBackgroundResource", tagBg)
                        views.setTextColor(TAG_IDS[i], tagColor)
                        views.setTextViewTextSize(TAG_IDS[i], TypedValue.COMPLEX_UNIT_SP, ((cfg.calMetaSp() - 2f) * gridComp).coerceAtLeast(9.5f))
                        views.setTextViewText(TAG_IDS[i], tagTxt)
                    } else {
                        views.setViewVisibility(TAG_IDS[i], View.INVISIBLE)
                        views.setTextViewText(TAG_IDS[i], "")
                    }

                    // BAL-safe 2nd tap on already-selected day immediately opens QuickAdd for that date!
                    if (isSelected) {
                        views.setOnClickPendingIntent(
                            CELL_IDS[i],
                            PendingIntent.getActivity(
                                context,
                                300 + i,
                                StarHelmWidgetProvider.quickAddIntent(context, cellYmd),
                                StarHelmWidgetProvider.immutableFlags()
                            )
                        )
                    } else {
                        val selectIntent = Intent(context, StarHelmCalendarWidgetProvider::class.java).apply {
                            action = ACTION_CAL_SELECT_DAY
                            putExtra(EXTRA_YMD, cellYmd)
                        }
                        views.setOnClickPendingIntent(
                            CELL_IDS[i],
                            PendingIntent.getBroadcast(context, 300 + i, selectIntent, StarHelmWidgetProvider.immutableFlags())
                        )
                    }

                    cursor.add(Calendar.DAY_OF_MONTH, 1)
                }

                // Week-collapse visibility: show only selected week row when collapsed!
                for (r in 0..5) {
                    val rowVis = when {
                        r == 5 && !needSixRows -> View.GONE
                        weekCollapsed -> if (r == selectedRowIdx) View.VISIBLE else View.GONE
                        else -> View.VISIBLE
                    }
                    views.setViewVisibility(ROW_IDS[r], rowVis)
                }

                // Bottom selected-day agenda header & live list (multi-day span aware)
                val selItems = StarHelmWidgetStore.loadItemsForDate(context, selectedYmd)
                val selLabel = buildSelectedDayHeader(selectedYmd, todayYmd, selItems.size)
                views.setTextViewText(R.id.cal_agenda_title, selLabel)

                if (selItems.isEmpty()) {
                    views.setViewVisibility(R.id.cal_agenda_list, View.GONE)
                    views.setViewVisibility(R.id.cal_agenda_empty, View.VISIBLE)
                } else {
                    views.setViewVisibility(R.id.cal_agenda_list, View.VISIBLE)
                    views.setViewVisibility(R.id.cal_agenda_empty, View.GONE)
                }

                val itemTemplate = Intent(context, StarHelmWidgetActionActivity::class.java).apply {
                    flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP
                }
                views.setPendingIntentTemplate(
                    R.id.cal_agenda_list,
                    PendingIntent.getActivity(context, 206, itemTemplate, StarHelmWidgetProvider.mutableFlags())
                )

                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                    val showHost = StarHelmWidgetStore.shouldShowHostBadges(selItems)
                    val styleKey = "\${cfg.fontSize}_\${cfg.theme}_\${cfg.showDueDate}_\${(comp * 100).toInt()}_\$showHost"
                    val builder = RemoteViews.RemoteCollectionItems.Builder()
                        .setHasStableIds(true)
                        .setViewTypeCount(1)
                    for (item in selItems) {
                        builder.addItem(
                            "\${item.id}_\$styleKey".hashCode().toLong(),
                            StarHelmWidgetStore.buildItemRemoteViews(context, item, "calendar", comp, cfg, showHost)
                        )
                    }
                    views.setRemoteAdapter(R.id.cal_agenda_list, builder.build())
                } else {
                    val serviceIntent = Intent(context, StarHelmCalendarWidgetService::class.java).apply {
                        putExtra(AppWidgetManager.EXTRA_APPWIDGET_ID, appWidgetId)
                        data = Uri.parse(toUri(Intent.URI_INTENT_SCHEME))
                    }
                    @Suppress("DEPRECATION")
                    views.setRemoteAdapter(R.id.cal_agenda_list, serviceIntent)
                    views.setEmptyView(R.id.cal_agenda_list, R.id.cal_agenda_empty)
                }

                mgr.updateAppWidget(appWidgetId, views)
            } catch (e: Exception) {
                Log.e(TAG, "updateAppWidget id=$appWidgetId failed", e)
            }
        }

        private fun buildSelectedDayHeader(ymd: String, todayYmd: String, count: Int): String {
            val parts = ymd.split("-")
            if (parts.size != 3) return "$ymd ($count)"
            val y = parts[0].toIntOrNull() ?: return "$ymd ($count)"
            val m = parts[1].toIntOrNull() ?: return "$ymd ($count)"
            val d = parts[2].toIntOrNull() ?: return "$ymd ($count)"
            val cal = Calendar.getInstance().apply { set(y, m - 1, d) }
            val wk = WEEKDAYS_CN[cal.get(Calendar.DAY_OF_WEEK) - 1]
            val lInfo = StarHelmLunar.getDayInfo(y, m, d)
            val rel = if (ymd == todayYmd) " · 今天" else ""
            val lunarPart = if (lInfo.lunarFull.isNotBlank()) " · \${lInfo.lunarFull}" else ""
            val statPart = when (lInfo.statutory) {
                "rest" -> " [休]"
                "work" -> " [班]"
                else -> ""
            }
            return "\${m}月\${d}日 \${wk}\${rel}\${lunarPart}\${statPart} (\${count})"
        }
    }

    override fun onEnabled(context: Context) {
        super.onEnabled(context)
        StarHelmWidgetSyncScheduler.schedulePeriodic(context)
    }

    override fun onUpdate(context: Context, appWidgetManager: AppWidgetManager, appWidgetIds: IntArray) {
        for (id in appWidgetIds) updateAppWidget(context, appWidgetManager, id)
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.S) {
            @Suppress("DEPRECATION")
            appWidgetManager.notifyAppWidgetViewDataChanged(appWidgetIds, R.id.cal_agenda_list)
        }
        StarHelmWidgetSyncScheduler.schedulePeriodic(context)
        StarHelmWidgetSyncScheduler.triggerImmediate(context, "cal_on_update", force = false)
    }

    override fun onAppWidgetOptionsChanged(context: Context, appWidgetManager: AppWidgetManager, appWidgetId: Int, newOptions: Bundle) {
        super.onAppWidgetOptionsChanged(context, appWidgetManager, appWidgetId, newOptions)
        updateAppWidget(context, appWidgetManager, appWidgetId)
    }

    override fun onReceive(context: Context, intent: Intent) {
        super.onReceive(context, intent)
        when (intent.action) {
            ACTION_CAL_PREV -> {
                StarHelmWidgetStore.shiftCalendarMonth(context, -1)
                updateAllWidgets(context)
            }
            ACTION_CAL_NEXT -> {
                StarHelmWidgetStore.shiftCalendarMonth(context, 1)
                updateAllWidgets(context)
            }
            ACTION_CAL_TODAY -> {
                StarHelmWidgetStore.resetCalendarToToday(context)
                updateAllWidgets(context)
                StarHelmWidgetSyncScheduler.triggerImmediate(context, "cal_today", force = false)
            }
            ACTION_CAL_REFRESH -> {
                updateAllWidgets(context)
                StarHelmWidgetSyncScheduler.triggerImmediate(
                    context,
                    "cal_manual_refresh",
                    force = true,
                    requireNetwork = false
                )
                Toast.makeText(context, "正在刷新日程…", Toast.LENGTH_SHORT).show()
            }
            ACTION_CAL_TOGGLE_WEEK -> {
                StarHelmWidgetStore.toggleCalendarWeekCollapsed(context)
                updateAllWidgets(context)
            }
            ACTION_CAL_SELECT_DAY -> {
                val ymd = intent.getStringExtra(EXTRA_YMD)
                if (!ymd.isNullOrBlank()) {
                    val (_, _, prevSel) = StarHelmWidgetStore.getCalendarState(context)
                    val isDouble = StarHelmWidgetStore.recordCalendarTapAndCheckDouble(context, ymd)
                    StarHelmWidgetStore.selectCalendarDay(context, ymd)
                    updateAllWidgets(context)
                    // Selected cells already bind a direct PendingIntent.getActivity (100% BAL-safe on Android 10-16).
                    // Guard legacy/double-tap broadcast launches cleanly so BAL never throws.
                    if (ymd == prevSel || isDouble) {
                        try {
                            val qa = StarHelmWidgetProvider.quickAddIntent(context, ymd)
                            context.startActivity(qa)
                        } catch (_: SecurityException) {
                        } catch (_: Throwable) {
                        }
                    }
                }
            }
        }
    }
}
`;

const WIDGET_COMPACT_PROVIDER_KT = `package dev.starhelm.mobile.widget

import android.app.PendingIntent
import android.appwidget.AppWidgetManager
import android.appwidget.AppWidgetProvider
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.os.Bundle
import android.util.Log
import android.util.TypedValue
import android.view.View
import android.widget.RemoteViews
import dev.starhelm.mobile.R
import java.util.Calendar

class StarHelmCompactWidgetProvider : AppWidgetProvider() {

    companion object {
        private const val TAG = "StarHelmCompactWidget"
        private val WEEKDAYS_CN = arrayOf("周日", "周一", "周二", "周三", "周四", "周五", "周六")
        private val ROW_IDS = intArrayOf(R.id.compact_row_0, R.id.compact_row_1, R.id.compact_row_2)
        private val CB_IDS = intArrayOf(R.id.compact_cb_0, R.id.compact_cb_1, R.id.compact_cb_2)
        private val TITLE_IDS = intArrayOf(R.id.compact_title_0, R.id.compact_title_1, R.id.compact_title_2)

        fun updateAllWidgets(context: Context) {
            try {
                val mgr = AppWidgetManager.getInstance(context)
                val ids = mgr.getAppWidgetIds(ComponentName(context, StarHelmCompactWidgetProvider::class.java))
                for (id in ids) updateAppWidget(context, mgr, id)
            } catch (e: Exception) {
                Log.e(TAG, "updateAllWidgets failed", e)
            }
        }

        fun updateAppWidget(context: Context, mgr: AppWidgetManager, appWidgetId: Int) {
            try {
                StarHelmLunar.ensureHolidaysLoaded(context)
                val cfg = StarHelmWidgetStore.getConfig(context)
                val comp = StarHelmWidgetStore.launcherScaleCompensation(mgr, appWidgetId)
                val views = RemoteViews(context.packageName, R.layout.widget_starhelm_compact)
                StarHelmWidgetStore.applyBackground(views, cfg, false)

                val now = Calendar.getInstance()
                val year = now.get(Calendar.YEAR)
                val month = now.get(Calendar.MONTH) + 1
                val day = now.get(Calendar.DAY_OF_MONTH)
                val wk = WEEKDAYS_CN[now.get(Calendar.DAY_OF_WEEK) - 1]
                val lInfo = StarHelmLunar.getDayInfo(year, month, day)

                val todayItems = StarHelmWidgetStore.loadFilteredItems(context, "today", "all", 50)
                val overdueCount = todayItems.count { it.overdue }

                views.setTextViewText(R.id.compact_month_wk, "\${month}月 · \${wk}")
                views.setTextColor(
                    R.id.compact_month_wk,
                    if (cfg.isLight()) 0xFF2563EB.toInt() else 0xFF8EA8D8.toInt()
                )
                val lunarBadge = buildString {
                    if (lInfo.lunarFull.isNotBlank()) append("农历").append(lInfo.lunarFull)
                    else if (lInfo.subLabel.isNotBlank()) append(lInfo.subLabel)
                    if (lInfo.statutory == "rest") append(" · 休")
                    else if (lInfo.statutory == "work") append(" · 班")
                    else if (lInfo.isFestivalOrTerm && lInfo.subLabel.isNotBlank()) append(" · ").append(lInfo.subLabel)
                }
                views.setTextViewText(R.id.compact_lunar_tv, lunarBadge)
                views.setViewVisibility(R.id.compact_lunar_tv, if (lunarBadge.isNotBlank()) View.VISIBLE else View.GONE)
                views.setTextColor(R.id.compact_lunar_tv, cfg.mutedTextColor())
                views.setTextViewText(R.id.compact_day_num, day.toString())
                views.setTextColor(R.id.compact_day_num, cfg.primaryTextColor())
                views.setTextViewText(R.id.compact_today_cnt, "今日 \${todayItems.size} 项")
                views.setTextColor(R.id.compact_today_cnt, cfg.secondaryTextColor())
                views.setTextColor(R.id.compact_right_title, cfg.secondaryTextColor())
                views.setTextColor(R.id.compact_empty, cfg.mutedTextColor())
                views.setImageViewResource(R.id.compact_btn_settings, cfg.iconSettings())
                views.setImageViewResource(R.id.compact_btn_add, cfg.iconAdd())
                if (overdueCount > 0) {
                    views.setViewVisibility(R.id.compact_overdue_pill, View.VISIBLE)
                    views.setTextViewText(R.id.compact_overdue_pill, "\${overdueCount} 项逾期·顺延")
                    views.setTextColor(
                        R.id.compact_overdue_pill,
                        if (cfg.isLight()) 0xFFDC2626.toInt() else 0xFFFF7B75.toInt()
                    )
                    val postponePi = PendingIntent.getBroadcast(
                        context,
                        409,
                        Intent(context, StarHelmWidgetProvider::class.java).apply {
                            action = StarHelmWidgetProvider.ACTION_POSTPONE_OVERDUE
                        },
                        StarHelmWidgetProvider.immutableFlags()
                    )
                    views.setOnClickPendingIntent(R.id.compact_overdue_pill, postponePi)
                } else {
                    views.setViewVisibility(R.id.compact_overdue_pill, View.GONE)
                }

                views.setOnClickPendingIntent(
                    R.id.compact_date_col,
                    PendingIntent.getActivity(
                        context,
                        401,
                        StarHelmWidgetProvider.calendarPopupIntent(context),
                        StarHelmWidgetProvider.immutableFlags()
                    )
                )
                val quickAddPi = PendingIntent.getActivity(
                    context,
                    402,
                    StarHelmWidgetProvider.quickAddIntent(context),
                    StarHelmWidgetProvider.immutableFlags()
                )
                views.setOnClickPendingIntent(R.id.compact_btn_add, quickAddPi)
                views.setOnClickPendingIntent(R.id.compact_empty, quickAddPi)
                views.setOnClickPendingIntent(
                    R.id.compact_btn_settings,
                    PendingIntent.getActivity(
                        context,
                        30000 + appWidgetId,
                        StarHelmWidgetProvider.settingsIntent(context, appWidgetId),
                        StarHelmWidgetProvider.immutableFlags()
                    )
                )

                if (todayItems.isEmpty()) {
                    views.setViewVisibility(R.id.compact_empty, View.VISIBLE)
                    for (i in 0..2) views.setViewVisibility(ROW_IDS[i], View.GONE)
                } else {
                    views.setViewVisibility(R.id.compact_empty, View.GONE)
                    for (i in 0..2) {
                        val item = todayItems.getOrNull(i)
                        if (item != null) {
                            views.setViewVisibility(ROW_IDS[i], View.VISIBLE)
                            views.setImageViewResource(CB_IDS[i], StarHelmWidgetStore.checkboxResForPriority(item.priority))
                            views.setTextViewText(TITLE_IDS[i], if (item.pinned) "★ \${item.title}" else item.title)
                            views.setTextColor(TITLE_IDS[i], cfg.primaryTextColor())
                            views.setTextViewTextSize(TITLE_IDS[i], TypedValue.COMPLEX_UNIT_SP, (cfg.titleSp() - 1f) * comp)

                            val toggleIntent = Intent(context, StarHelmWidgetActionActivity::class.java).apply {
                                putExtra(StarHelmWidgetProvider.EXTRA_ITEM_ACTION, "toggle")
                                putExtra(StarHelmWidgetProvider.EXTRA_TASK_ID, item.id)
                                flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP
                            }
                            views.setOnClickPendingIntent(
                                CB_IDS[i],
                                PendingIntent.getActivity(context, 410 + i, toggleIntent, StarHelmWidgetProvider.immutableFlags())
                            )

                            val openIntent = Intent(context, StarHelmWidgetActionActivity::class.java).apply {
                                putExtra(StarHelmWidgetProvider.EXTRA_ITEM_ACTION, "open")
                                putExtra(StarHelmWidgetProvider.EXTRA_TASK_ID, item.id)
                                putExtra(StarHelmWidgetProvider.EXTRA_LIST_SOURCE, "today")
                                flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP
                            }
                            views.setOnClickPendingIntent(
                                TITLE_IDS[i],
                                PendingIntent.getActivity(context, 420 + i, openIntent, StarHelmWidgetProvider.immutableFlags())
                            )
                        } else {
                            views.setViewVisibility(ROW_IDS[i], View.GONE)
                        }
                    }
                }

                mgr.updateAppWidget(appWidgetId, views)
            } catch (e: Exception) {
                Log.e(TAG, "updateAppWidget id=$appWidgetId failed", e)
            }
        }
    }

    override fun onEnabled(context: Context) {
        super.onEnabled(context)
        StarHelmWidgetSyncScheduler.schedulePeriodic(context)
    }

    override fun onUpdate(context: Context, appWidgetManager: AppWidgetManager, appWidgetIds: IntArray) {
        for (id in appWidgetIds) updateAppWidget(context, appWidgetManager, id)
        StarHelmWidgetSyncScheduler.schedulePeriodic(context)
        StarHelmWidgetSyncScheduler.triggerImmediate(context, "compact_on_update", force = false)
    }

    override fun onAppWidgetOptionsChanged(context: Context, appWidgetManager: AppWidgetManager, appWidgetId: Int, newOptions: Bundle) {
        super.onAppWidgetOptionsChanged(context, appWidgetManager, appWidgetId, newOptions)
        updateAppWidget(context, appWidgetManager, appWidgetId)
    }
}
`;

const WIDGET_QUICKADD_PROVIDER_KT = `package dev.starhelm.mobile.widget

import android.app.PendingIntent
import android.appwidget.AppWidgetManager
import android.appwidget.AppWidgetProvider
import android.content.ComponentName
import android.content.Context
import android.os.Bundle
import android.util.Log
import android.util.TypedValue
import android.widget.RemoteViews
import dev.starhelm.mobile.R

class StarHelmQuickAddWidgetProvider : AppWidgetProvider() {

    companion object {
        private const val TAG = "StarHelmQuickAddWidget"

        fun updateAllWidgets(context: Context) {
            try {
                val mgr = AppWidgetManager.getInstance(context)
                val ids = mgr.getAppWidgetIds(ComponentName(context, StarHelmQuickAddWidgetProvider::class.java))
                for (id in ids) updateAppWidget(context, mgr, id)
            } catch (e: Exception) {
                Log.e(TAG, "updateAllWidgets failed", e)
            }
        }

        fun updateAppWidget(context: Context, mgr: AppWidgetManager, appWidgetId: Int) {
            try {
                val cfg = StarHelmWidgetStore.getConfig(context)
                val comp = StarHelmWidgetStore.launcherScaleCompensation(mgr, appWidgetId)
                val views = RemoteViews(context.packageName, R.layout.widget_starhelm_quickadd)
                StarHelmWidgetStore.applyBackground(views, cfg, true)

                val todayCount = StarHelmWidgetStore.loadFilteredItems(context, "today", "all", 100).size
                views.setTextViewText(R.id.qa_today_pill, "今 \${todayCount}")
                views.setTextColor(R.id.qa_input_hint, cfg.primaryTextColor())
                views.setTextViewTextSize(R.id.qa_input_hint, TypedValue.COMPLEX_UNIT_SP, cfg.titleSp() * comp)
                views.setTextColor(R.id.qa_today_pill, cfg.secondaryTextColor())
                views.setInt(R.id.qa_today_pill, "setBackgroundResource", cfg.pillInactiveBg())
                views.setInt(R.id.qa_btn_calendar, "setBackgroundResource", cfg.pillInactiveBg())
                views.setInt(R.id.qa_btn_settings, "setBackgroundResource", cfg.pillInactiveBg())
                views.setImageViewResource(R.id.qa_btn_calendar, cfg.iconCalendar())
                views.setImageViewResource(R.id.qa_btn_settings, cfg.iconSettings())

                val addPi = PendingIntent.getActivity(
                    context,
                    501,
                    StarHelmWidgetProvider.quickAddIntent(context),
                    StarHelmWidgetProvider.immutableFlags()
                )
                views.setOnClickPendingIntent(R.id.qa_input_hint, addPi)
                views.setOnClickPendingIntent(R.id.qa_btn_add, addPi)

                val calPi = PendingIntent.getActivity(
                    context,
                    503,
                    StarHelmWidgetProvider.calendarPopupIntent(context),
                    StarHelmWidgetProvider.immutableFlags()
                )
                views.setOnClickPendingIntent(R.id.qa_today_pill, calPi)
                views.setOnClickPendingIntent(R.id.qa_btn_calendar, calPi)

                views.setOnClickPendingIntent(
                    R.id.qa_btn_settings,
                    PendingIntent.getActivity(
                        context,
                        40000 + appWidgetId,
                        StarHelmWidgetProvider.settingsIntent(context, appWidgetId),
                        StarHelmWidgetProvider.immutableFlags()
                    )
                )

                mgr.updateAppWidget(appWidgetId, views)
            } catch (e: Exception) {
                Log.e(TAG, "updateAppWidget id=$appWidgetId failed", e)
            }
        }
    }

    override fun onEnabled(context: Context) {
        super.onEnabled(context)
        StarHelmWidgetSyncScheduler.schedulePeriodic(context)
    }

    override fun onUpdate(context: Context, appWidgetManager: AppWidgetManager, appWidgetIds: IntArray) {
        for (id in appWidgetIds) updateAppWidget(context, appWidgetManager, id)
        StarHelmWidgetSyncScheduler.schedulePeriodic(context)
        StarHelmWidgetSyncScheduler.triggerImmediate(context, "quickadd_on_update", force = false)
    }

    override fun onAppWidgetOptionsChanged(context: Context, appWidgetManager: AppWidgetManager, appWidgetId: Int, newOptions: Bundle) {
        super.onAppWidgetOptionsChanged(context, appWidgetManager, appWidgetId, newOptions)
        updateAppWidget(context, appWidgetManager, appWidgetId)
    }
}
`;

const WIDGET_SERVICE_KT = `package dev.starhelm.mobile.widget

import android.content.Context
import android.content.Intent
import android.widget.RemoteViews
import android.widget.RemoteViewsService
import dev.starhelm.mobile.R

class StarHelmWidgetService : RemoteViewsService() {
    override fun onGetViewFactory(intent: Intent): RemoteViewsFactory {
        return StarHelmWidgetFactory(applicationContext)
    }
}

private class StarHelmWidgetFactory(private val context: Context) : RemoteViewsService.RemoteViewsFactory {
    @Volatile
    private var rows: List<WidgetListRow> = emptyList()
    @Volatile
    private var cachedCfg: WidgetAppearanceConfig = WidgetAppearanceConfig()
    @Volatile
    private var cachedView: String = "today"

    override fun onCreate() {}

    @Volatile
    private var showHostBadges: Boolean = false

    override fun onDataSetChanged() {
        cachedCfg = StarHelmWidgetStore.getConfig(context)
        val curView = StarHelmWidgetStore.getCurrentView(context)
        cachedView = curView
        val items = StarHelmWidgetStore.loadFilteredItems(
            context,
            curView,
            StarHelmWidgetStore.getStatusFilter(context),
            50
        )
        showHostBadges = StarHelmWidgetStore.shouldShowHostBadges(items)
        rows = StarHelmWidgetStore.buildDisplayRows(items, curView)
    }

    override fun onDestroy() {
        rows = emptyList()
    }

    override fun getCount(): Int = rows.size

    override fun getViewAt(position: Int): RemoteViews {
        val snap = rows
        if (position < 0 || position >= snap.size) {
            return RemoteViews(context.packageName, R.layout.widget_starhelm_item)
        }
        val row = snap[position]
        val cfg = cachedCfg
        return if (row.isSection) {
            StarHelmWidgetStore.buildSectionRemoteViews(context, row.sectionTitle, row.isOverdueSection, 1f, cfg)
        } else {
            val task = row.task ?: return RemoteViews(context.packageName, R.layout.widget_starhelm_item)
            StarHelmWidgetStore.buildItemRemoteViews(context, task, cachedView, 1f, cfg, showHostBadges)
        }
    }

    override fun getLoadingView(): RemoteViews? = null
    override fun getViewTypeCount(): Int = 2
    override fun getItemId(position: Int): Long {
        val r = rows.getOrNull(position) ?: return position.toLong()
        return if (r.isSection) ("sec_" + r.sectionTitle).hashCode().toLong() else (r.task?.id?.hashCode()?.toLong() ?: position.toLong())
    }
    override fun hasStableIds(): Boolean = true
}

class StarHelmCalendarWidgetService : RemoteViewsService() {
    override fun onGetViewFactory(intent: Intent): RemoteViewsFactory {
        return StarHelmCalendarWidgetFactory(applicationContext)
    }
}

private class StarHelmCalendarWidgetFactory(private val context: Context) : RemoteViewsService.RemoteViewsFactory {
    @Volatile
    private var items: List<WidgetTaskItem> = emptyList()
    @Volatile
    private var cachedCfg: WidgetAppearanceConfig = WidgetAppearanceConfig()

    @Volatile
    private var showHostBadges: Boolean = false

    override fun onCreate() {}

    override fun onDataSetChanged() {
        cachedCfg = StarHelmWidgetStore.getConfig(context)
        val (_, _, selectedYmd) = StarHelmWidgetStore.getCalendarState(context)
        val loaded = StarHelmWidgetStore.loadItemsForDate(context, selectedYmd)
        showHostBadges = StarHelmWidgetStore.shouldShowHostBadges(loaded)
        items = loaded
    }

    override fun onDestroy() {
        items = emptyList()
    }

    override fun getCount(): Int = items.size

    override fun getViewAt(position: Int): RemoteViews {
        val snap = items
        if (position < 0 || position >= snap.size) {
            return RemoteViews(context.packageName, R.layout.widget_starhelm_item)
        }
        return StarHelmWidgetStore.buildItemRemoteViews(context, snap[position], "calendar", 1f, cachedCfg, showHostBadges)
    }

    override fun getLoadingView(): RemoteViews? = null
    override fun getViewTypeCount(): Int = 1
    override fun getItemId(position: Int): Long = items.getOrNull(position)?.id?.hashCode()?.toLong() ?: position.toLong()
    override fun hasStableIds(): Boolean = true
}
`;

const WIDGET_BRIDGE_MODULE_KT = `package dev.starhelm.mobile.widget

import android.util.Log
import com.facebook.react.bridge.Promise
import com.facebook.react.bridge.ReactApplicationContext
import com.facebook.react.bridge.ReactContextBaseJavaModule
import com.facebook.react.bridge.ReactMethod

class StarHelmWidgetBridgeModule(private val reactCtx: ReactApplicationContext) :
    ReactContextBaseJavaModule(reactCtx) {

    override fun getName(): String = "StarHelmWidgetBridge"

    @ReactMethod
    fun updateTasks(tasksJson: String, promise: Promise) {
        try {
            StarHelmWidgetStore.saveTasksJson(reactCtx, tasksJson)
            StarHelmWidgetStore.updateAllWidgetTypes(reactCtx)
            StarHelmWidgetSyncScheduler.schedulePeriodic(reactCtx)
            promise.resolve(true)
        } catch (e: Exception) {
            Log.e("StarHelmWidget", "Bridge updateTasks failed", e)
            promise.reject("WIDGET_UPDATE_ERR", e)
        }
    }

    @ReactMethod
    fun updateStations(stationsJson: String, promise: Promise) {
        try {
            StarHelmWidgetStore.saveStationsJson(reactCtx, stationsJson)
            promise.resolve(true)
        } catch (e: Exception) {
            Log.e("StarHelmWidget", "Bridge updateStations failed", e)
            promise.reject("WIDGET_STATIONS_ERR", e)
        }
    }

    @ReactMethod
    fun updatePeers(peersJson: String, promise: Promise) {
        try {
            StarHelmWidgetStore.savePeersJson(reactCtx, peersJson)
            promise.resolve(true)
        } catch (e: Exception) {
            Log.e("StarHelmWidget", "Bridge updatePeers failed", e)
            promise.reject("WIDGET_PEERS_ERR", e)
        }
    }

    @ReactMethod
    fun updateImageCache(imageCacheJson: String, promise: Promise) {
        try {
            StarHelmWidgetStore.saveImageCacheJson(reactCtx, imageCacheJson)
            StarHelmWidgetStore.invalidateSnapshotCache()
            StarHelmWidgetStore.updateAllWidgetTypes(reactCtx)
            promise.resolve(true)
        } catch (e: Exception) {
            Log.e("StarHelmWidget", "Bridge updateImageCache failed", e)
            promise.reject("WIDGET_IMAGE_CACHE_ERR", e)
        }
    }

    @ReactMethod
    fun getPendingActions(promise: Promise) {
        try {
            promise.resolve(StarHelmWidgetStore.getPendingActionsJson(reactCtx))
        } catch (e: Exception) {
            promise.reject("WIDGET_READ_ERR", e)
        }
    }

    @ReactMethod
    fun removePendingActions(taskIdsJson: String, promise: Promise) {
        try {
            StarHelmWidgetStore.removePendingActions(reactCtx, taskIdsJson)
            promise.resolve(true)
        } catch (e: Exception) {
            promise.reject("WIDGET_REMOVE_ERR", e)
        }
    }

    @ReactMethod
    fun clearPendingActions(promise: Promise) {
        try {
            StarHelmWidgetStore.clearPendingActions(reactCtx)
            promise.resolve(true)
        } catch (e: Exception) {
            promise.reject("WIDGET_CLEAR_ERR", e)
        }
    }

    @ReactMethod
    fun getPendingCreates(promise: Promise) {
        try {
            promise.resolve(StarHelmWidgetStore.getPendingCreatesJson(reactCtx))
        } catch (e: Exception) {
            promise.reject("WIDGET_READ_CREATES_ERR", e)
        }
    }

    @ReactMethod
    fun removePendingCreates(idsJson: String, promise: Promise) {
        try {
            StarHelmWidgetStore.removePendingCreates(reactCtx, idsJson)
            promise.resolve(true)
        } catch (e: Exception) {
            promise.reject("WIDGET_REMOVE_CREATES_ERR", e)
        }
    }
}
`;

const WIDGET_BRIDGE_PACKAGE_KT = `package dev.starhelm.mobile.widget

import com.facebook.react.ReactPackage
import com.facebook.react.bridge.NativeModule
import com.facebook.react.bridge.ReactApplicationContext
import com.facebook.react.uimanager.ViewManager

class StarHelmWidgetBridgePackage : ReactPackage {
    override fun createNativeModules(reactContext: ReactApplicationContext): List<NativeModule> {
        return listOf(StarHelmWidgetBridgeModule(reactContext))
    }

    override fun createViewManagers(reactContext: ReactApplicationContext): List<ViewManager<*, *>> {
        return emptyList()
    }
}
`;

const WIDGET_POPUP_STYLES_XML = `<?xml version="1.0" encoding="utf-8"?>
<resources>
    <style name="StarHelmWidgetPopupTheme" parent="@android:style/Theme.Translucent.NoTitleBar">
        <item name="android:windowIsTranslucent">true</item>
        <item name="android:windowBackground">@android:color/transparent</item>
        <item name="android:colorBackgroundCacheHint">@null</item>
        <item name="android:backgroundDimEnabled">true</item>
        <item name="android:backgroundDimAmount">0.28</item>
        <item name="android:windowDrawsSystemBarBackgrounds">true</item>
        <item name="android:statusBarColor">@android:color/transparent</item>
        <item name="android:navigationBarColor">@android:color/transparent</item>
    </style>
</resources>
`;

const WIDGET_POPUP_STYLES_V31_XML = `<?xml version="1.0" encoding="utf-8"?>
<resources>
    <style name="StarHelmWidgetPopupTheme" parent="@android:style/Theme.Translucent.NoTitleBar">
        <item name="android:windowIsTranslucent">true</item>
        <item name="android:windowBackground">@android:color/transparent</item>
        <item name="android:colorBackgroundCacheHint">@null</item>
        <item name="android:backgroundDimEnabled">true</item>
        <item name="android:backgroundDimAmount">0.28</item>
        <item name="android:windowDrawsSystemBarBackgrounds">true</item>
        <item name="android:statusBarColor">@android:color/transparent</item>
        <item name="android:navigationBarColor">@android:color/transparent</item>
        <item name="android:windowBlurBehindEnabled">true</item>
        <item name="android:windowBlurBehindRadius">24dp</item>
    </style>
</resources>
`;

function writeAndroidWidgetFiles(platformProjectRoot) {
  const resDir = path.join(platformProjectRoot, 'app', 'src', 'main', 'res');
  const drawableDir = path.join(resDir, 'drawable');
  const layoutDir = path.join(resDir, 'layout');
  const xmlDir = path.join(resDir, 'xml');
  const valuesDir = path.join(resDir, 'values');
  const valuesV31Dir = path.join(resDir, 'values-v31');
  const ktDir = path.join(
    platformProjectRoot,
    'app',
    'src',
    'main',
    'java',
    'dev',
    'starhelm',
    'mobile',
    'widget',
  );

  for (const dir of [drawableDir, layoutDir, xmlDir, valuesDir, valuesV31Dir, ktDir]) {
    fs.mkdirSync(dir, { recursive: true });
  }

  // Translucent Frosted Glass Popup Theme (API <31 fallback + API 31+ native windowBlurBehind)
  fs.writeFileSync(path.join(valuesDir, 'starhelm_widget_styles.xml'), WIDGET_POPUP_STYLES_XML, 'utf8');
  fs.writeFileSync(path.join(valuesV31Dir, 'starhelm_widget_styles.xml'), WIDGET_POPUP_STYLES_V31_XML, 'utf8');

  // Drawables
  fs.writeFileSync(path.join(drawableDir, 'widget_starhelm_bg.xml'), WIDGET_BG_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_bg_dark.xml'), WIDGET_BG_DARK_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_bg_amoled.xml'), WIDGET_BG_AMOLED_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_bg_light.xml'), WIDGET_BG_LIGHT_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_capsule_bg.xml'), WIDGET_CAPSULE_BG_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_capsule_dark.xml'), WIDGET_CAPSULE_DARK_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_capsule_amoled.xml'), WIDGET_CAPSULE_AMOLED_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_capsule_light.xml'), WIDGET_CAPSULE_LIGHT_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_pill_bg.xml'), WIDGET_PILL_BG_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_pill_light_bg.xml'), WIDGET_PILL_LIGHT_BG_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_pill_active.xml'), WIDGET_PILL_ACTIVE_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_today_circle.xml'), WIDGET_TODAY_CIRCLE_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_cal_cell_selected.xml'), WIDGET_CAL_CELL_SELECTED_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_cal_cell_normal.xml'), WIDGET_CAL_CELL_NORMAL_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_cal_cell_light_normal.xml'), WIDGET_CAL_CELL_LIGHT_NORMAL_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_tag_p5.xml'), WIDGET_TAG_P5_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_tag_p3.xml'), WIDGET_TAG_P3_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_tag_p1.xml'), WIDGET_TAG_P1_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_tag_span.xml'), WIDGET_TAG_SPAN_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_accent_circle.xml'), WIDGET_ACCENT_CIRCLE_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_overdue_badge.xml'), WIDGET_OVERDUE_BADGE_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_host_pill_dark.xml'), WIDGET_HOST_PILL_DARK_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_host_pill_light.xml'), WIDGET_HOST_PILL_LIGHT_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'ic_widget_chevron.xml'), ICON_CHEVRON_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'ic_widget_chevron_light.xml'), ICON_CHEVRON_LIGHT_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'ic_widget_prev.xml'), ICON_PREV_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'ic_widget_prev_light.xml'), ICON_PREV_LIGHT_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'ic_widget_next.xml'), ICON_NEXT_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'ic_widget_next_light.xml'), ICON_NEXT_LIGHT_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'ic_widget_add.xml'), ICON_ADD_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'ic_widget_add_light.xml'), ICON_ADD_LIGHT_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'ic_widget_calendar.xml'), ICON_CALENDAR_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'ic_widget_calendar_light.xml'), ICON_CALENDAR_LIGHT_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'ic_widget_more.xml'), ICON_MORE_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'ic_widget_settings.xml'), ICON_SETTINGS_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'ic_widget_settings_light.xml'), ICON_SETTINGS_LIGHT_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'ic_widget_search.xml'), ICON_SEARCH_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'ic_widget_search_light.xml'), ICON_SEARCH_LIGHT_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'ic_widget_refresh.xml'), ICON_REFRESH_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'ic_widget_refresh_light.xml'), ICON_REFRESH_LIGHT_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_cb_p5.xml'), makeCheckboxDrawable('#E5534B'), 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_cb_p3.xml'), makeCheckboxDrawable('#F0B43C'), 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_cb_p1.xml'), makeCheckboxDrawable('#4C8DFF'), 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_cb_p0.xml'), makeCheckboxDrawable('#7A808E'), 'utf8');

  // Provider Metadata XMLs
  fs.writeFileSync(path.join(xmlDir, 'widget_starhelm_info.xml'), WIDGET_LIST_INFO_XML, 'utf8');
  fs.writeFileSync(path.join(xmlDir, 'widget_calendar_info.xml'), WIDGET_CALENDAR_INFO_XML, 'utf8');
  fs.writeFileSync(path.join(xmlDir, 'widget_compact_info.xml'), WIDGET_COMPACT_INFO_XML, 'utf8');
  fs.writeFileSync(path.join(xmlDir, 'widget_quickadd_info.xml'), WIDGET_QUICKADD_INFO_XML, 'utf8');

  // Layouts + Picker Previews
  fs.writeFileSync(path.join(layoutDir, 'widget_starhelm.xml'), WIDGET_LAYOUT_XML, 'utf8');
  fs.writeFileSync(path.join(layoutDir, 'widget_starhelm_preview.xml'), WIDGET_LIST_PREVIEW_XML, 'utf8');
  fs.writeFileSync(path.join(layoutDir, 'widget_starhelm_item.xml'), WIDGET_ITEM_XML, 'utf8');
  fs.writeFileSync(path.join(layoutDir, 'widget_starhelm_section.xml'), WIDGET_SECTION_XML, 'utf8');
  fs.writeFileSync(path.join(layoutDir, 'widget_starhelm_calendar.xml'), WIDGET_CALENDAR_LAYOUT_XML, 'utf8');
  fs.writeFileSync(path.join(layoutDir, 'widget_calendar_preview.xml'), WIDGET_CALENDAR_PREVIEW_XML, 'utf8');
  fs.writeFileSync(path.join(layoutDir, 'widget_starhelm_compact.xml'), WIDGET_COMPACT_LAYOUT_XML, 'utf8');
  fs.writeFileSync(path.join(layoutDir, 'widget_compact_preview.xml'), WIDGET_COMPACT_PREVIEW_XML, 'utf8');
  fs.writeFileSync(path.join(layoutDir, 'widget_starhelm_quickadd.xml'), WIDGET_QUICKADD_LAYOUT_XML, 'utf8');
  fs.writeFileSync(path.join(layoutDir, 'widget_quickadd_preview.xml'), WIDGET_QUICKADD_PREVIEW_XML, 'utf8');

  // Kotlin Sources
  fs.writeFileSync(path.join(ktDir, 'StarHelmLunar.kt'), WIDGET_LUNAR_KT, 'utf8');
  fs.writeFileSync(path.join(ktDir, 'StarHelmWidgetStore.kt'), WIDGET_STORE_KT, 'utf8');
  fs.writeFileSync(path.join(ktDir, 'StarHelmWidgetActionActivity.kt'), WIDGET_ACTION_ACTIVITY_KT, 'utf8');
  fs.writeFileSync(path.join(ktDir, 'StarHelmWidgetConfigActivity.kt'), WIDGET_CONFIG_ACTIVITY_KT, 'utf8');
  fs.writeFileSync(path.join(ktDir, 'StarHelmWidgetQuickAddActivity.kt'), WIDGET_QUICKADD_ACTIVITY_KT, 'utf8');
  fs.writeFileSync(path.join(ktDir, 'StarHelmWidgetCalendarPopupActivity.kt'), WIDGET_CALENDAR_POPUP_ACTIVITY_KT, 'utf8');
  fs.writeFileSync(path.join(ktDir, 'StarHelmMarkdownRenderer.kt'), WIDGET_MARKDOWN_RENDERER_KT, 'utf8');
  fs.writeFileSync(path.join(ktDir, 'StarHelmWidgetImageViewerActivity.kt'), WIDGET_IMAGE_VIEWER_ACTIVITY_KT, 'utf8');
  fs.writeFileSync(path.join(ktDir, 'StarHelmWidgetTaskDetailActivity.kt'), WIDGET_RICH_TASK_DETAIL_ACTIVITY_KT, 'utf8');
  fs.writeFileSync(path.join(ktDir, 'StarHelmWidgetCelebration.kt'), WIDGET_CELEBRATION_FX_KT, 'utf8');
  fs.writeFileSync(path.join(ktDir, 'StarHelmWidgetGlass.kt'), WIDGET_GLASS_HELPER_KT, 'utf8');
  fs.writeFileSync(path.join(ktDir, 'StarHelmWidgetViewPickerActivity.kt'), WIDGET_VIEW_PICKER_ACTIVITY_KT, 'utf8');
  fs.writeFileSync(path.join(ktDir, 'StarHelmWidgetSearchActivity.kt'), WIDGET_SEARCH_ACTIVITY_KT, 'utf8');
  fs.writeFileSync(path.join(ktDir, 'StarHelmWidgetProvider.kt'), WIDGET_PROVIDER_KT, 'utf8');
  fs.writeFileSync(path.join(ktDir, 'StarHelmCalendarWidgetProvider.kt'), WIDGET_CALENDAR_PROVIDER_KT, 'utf8');
  fs.writeFileSync(path.join(ktDir, 'StarHelmCompactWidgetProvider.kt'), WIDGET_COMPACT_PROVIDER_KT, 'utf8');
  fs.writeFileSync(path.join(ktDir, 'StarHelmQuickAddWidgetProvider.kt'), WIDGET_QUICKADD_PROVIDER_KT, 'utf8');
  fs.writeFileSync(path.join(ktDir, 'StarHelmWidgetService.kt'), WIDGET_SERVICE_KT, 'utf8');
  fs.writeFileSync(path.join(ktDir, 'StarHelmWidgetSyncWorker.kt'), WIDGET_SYNC_WORKER_KT, 'utf8');
  fs.writeFileSync(path.join(ktDir, 'StarHelmPushSyncReceiver.kt'), PUSH_SYNC_RECEIVER_KT, 'utf8');
  fs.writeFileSync(path.join(ktDir, 'StarHelmWidgetBridgeModule.kt'), WIDGET_BRIDGE_MODULE_KT, 'utf8');
  fs.writeFileSync(path.join(ktDir, 'StarHelmWidgetBridgePackage.kt'), WIDGET_BRIDGE_PACKAGE_KT, 'utf8');
}

function patchMainApplicationSource(src) {
  let out = String(src || '');
  const importLine = 'import dev.starhelm.mobile.widget.StarHelmWidgetBridgePackage';
  if (!out.includes(importLine)) {
    out = out.replace(/(package\s+[\w.]+\s*\r?\n)/, `$1${importLine}\n`);
  }
  if (!out.includes('StarHelmWidgetBridgePackage()')) {
    if (/val\s+packages\s*=\s*PackageList\(this\)\.packages/.test(out)) {
      out = out.replace(
        /(val\s+packages\s*=\s*PackageList\(this\)\.packages)/,
        '$1\n            packages.add(StarHelmWidgetBridgePackage())',
      );
    } else if (/PackageList\(this\)\.packages\.apply\s*\{/.test(out)) {
      out = out.replace(
        /(PackageList\(this\)\.packages\.apply\s*\{)/,
        '$1\n            add(StarHelmWidgetBridgePackage())',
      );
    } else if (/return\s+PackageList\(this\)\.packages/.test(out)) {
      out = out.replace(
        /return\s+PackageList\(this\)\.packages/,
        'return PackageList(this).packages.apply { add(StarHelmWidgetBridgePackage()) }',
      );
    } else {
      throw new Error('withStarHelmWidget: failed to locate PackageList(this).packages in MainApplication');
    }
  }
  return out;
}

function ensureWidgetReceiver(app, name, label, infoResource) {
  app.receiver = app.receiver || [];
  const existing = app.receiver.find(r => r?.$?.['android:name'] === name);
  if (existing) {
    existing.$['android:label'] = label;
    return;
  }
  app.receiver.push({
    $: {
      'android:name': name,
      'android:exported': 'true',
      'android:label': label,
    },
    'intent-filter': [
      {
        action: [{ $: { 'android:name': 'android.appwidget.action.APPWIDGET_UPDATE' } }],
      },
    ],
    'meta-data': [
      {
        $: {
          'android:name': 'android.appwidget.provider',
          'android:resource': infoResource,
        },
      },
    ],
  });
}

function ensureWidgetService(app, name) {
  app.service = app.service || [];
  const exists = app.service.some(s => s?.$?.['android:name'] === name);
  if (exists) return;
  app.service.push({
    $: {
      'android:name': name,
      'android:permission': 'android.permission.BIND_REMOTEVIEWS',
      'android:exported': 'false',
    },
  });
}

function withStarHelmWidget(config) {
  let withAndroidManifest;
  let withAppBuildGradle;
  let withDangerousMod;
  let withMainApplication;
  let withStringsXml;
  let AndroidConfig;
  try {
    ({
      withAndroidManifest,
      withAppBuildGradle,
      withDangerousMod,
      withMainApplication,
      withStringsXml,
      AndroidConfig,
    } = require('@expo/config-plugins'));
  } catch {
    return config;
  }

  if (withAppBuildGradle) {
    config = withAppBuildGradle(config, cfg => {
      if (cfg.modResults?.contents && !cfg.modResults.contents.includes('androidx.work:work-runtime-ktx')) {
        cfg.modResults.contents = cfg.modResults.contents.replace(
          /implementation\("com\.facebook\.react:react-android"\)/,
          'implementation("com.facebook.react:react-android")\n    implementation("androidx.work:work-runtime-ktx:2.9.1")',
        );
      }
      return cfg;
    });
  }

  config = withDangerousMod(config, [
    'android',
    async cfg => {
      writeAndroidWidgetFiles(cfg.modRequest.platformProjectRoot);
      return cfg;
    },
  ]);

  if (withStringsXml && AndroidConfig?.Strings?.setStringItem) {
    config = withStringsXml(config, cfg => {
      cfg.modResults = AndroidConfig.Strings.setStringItem(
        [
          {
            $: { name: 'widget_starhelm_description', translatable: 'false' },
            _: '星舵待办清单（时间/状态筛选、勾选完成与 AI 快建）',
          },
          {
            $: { name: 'widget_calendar_description', translatable: 'false' },
            _: '星舵月历视图（切月、点选任意日期查看与添加当日待办）',
          },
          {
            $: { name: 'widget_compact_description', translatable: 'false' },
            _: '星舵今日速览（日期统计、逾期提醒与顶部待办勾选）',
          },
          {
            $: { name: 'widget_quickadd_description', translatable: 'false' },
            _: '星舵快速添加栏（一键新建待办、查看今日计数与月历）',
          },
        ],
        cfg.modResults,
      );
      return cfg;
    });
  }

  config = withAndroidManifest(config, cfg => {
    const manifest = cfg.modResults.manifest;
    const app = manifest.application?.[0];
    if (!app) return cfg;

    // 0. Ensure VIBRATE permission for crisp haptic feedback on widget task completion
    manifest['uses-permission'] = manifest['uses-permission'] || [];
    if (!manifest['uses-permission'].some(p => p?.$?.['android:name'] === 'android.permission.VIBRATE')) {
      manifest['uses-permission'].push({
        $: { 'android:name': 'android.permission.VIBRATE' },
      });
    }

    // 1. Exported AppWidgetProvider receivers (all 4 TickTick-aligned home screen widgets!)
    ensureWidgetReceiver(app, '.widget.StarHelmWidgetProvider', '星舵待办清单', '@xml/widget_starhelm_info');
    ensureWidgetReceiver(app, '.widget.StarHelmCalendarWidgetProvider', '星舵月历视图', '@xml/widget_calendar_info');
    ensureWidgetReceiver(app, '.widget.StarHelmCompactWidgetProvider', '星舵今日速览', '@xml/widget_compact_info');
    ensureWidgetReceiver(app, '.widget.StarHelmQuickAddWidgetProvider', '星舵快速添加', '@xml/widget_quickadd_info');

    // 1b. Passive FCM BroadcastReceiver for instant widget sync when app is killed/backgrounded
    app.receiver = app.receiver || [];
    if (!app.receiver.some(r => r?.$?.['android:name'] === '.widget.StarHelmPushSyncReceiver')) {
      app.receiver.push({
        $: {
          'android:name': '.widget.StarHelmPushSyncReceiver',
          'android:exported': 'true',
          'android:permission': 'com.google.android.c2dm.permission.SEND',
        },
        'intent-filter': [
          {
            action: [{ $: { 'android:name': 'com.google.android.c2dm.intent.RECEIVE' } }],
          },
        ],
      });
    }

    // 2. Widget trampoline + TickTick-aligned Settings & Translucent Floating Overlay Activities
    app.activity = app.activity || [];
    const ensureActivity = (name, entry) => {
      const existing = app.activity.find(a => a?.$?.['android:name'] === name);
      if (existing) {
        if (entry?.$?.['android:theme']) {
          existing.$['android:theme'] = entry.$['android:theme'];
        }
        return;
      }
      app.activity.push(entry);
    };
    ensureActivity('.widget.StarHelmWidgetActionActivity', {
      $: {
        'android:name': '.widget.StarHelmWidgetActionActivity',
        'android:exported': 'false',
        'android:theme': '@android:style/Theme.NoDisplay',
        'android:excludeFromRecents': 'true',
        'android:noHistory': 'true',
        'android:taskAffinity': '',
      },
    });
    ensureActivity('.widget.StarHelmWidgetConfigActivity', {
      $: {
        'android:name': '.widget.StarHelmWidgetConfigActivity',
        'android:exported': 'true',
        'android:label': '星舵小组件设置',
        'android:theme': '@android:style/Theme.DeviceDefault.NoActionBar',
        'android:excludeFromRecents': 'true',
        'android:taskAffinity': '',
      },
      'intent-filter': [
        {
          action: [{ $: { 'android:name': 'android.appwidget.action.APPWIDGET_CONFIGURE' } }],
        },
      ],
    });
    ensureActivity('.widget.StarHelmWidgetQuickAddActivity', {
      $: {
        'android:name': '.widget.StarHelmWidgetQuickAddActivity',
        'android:exported': 'false',
        'android:theme': '@style/StarHelmWidgetPopupTheme',
        'android:excludeFromRecents': 'true',
        'android:taskAffinity': '',
        'android:windowSoftInputMode': 'adjustResize|stateVisible',
      },
    });
    ensureActivity('.widget.StarHelmWidgetCalendarPopupActivity', {
      $: {
        'android:name': '.widget.StarHelmWidgetCalendarPopupActivity',
        'android:exported': 'false',
        'android:theme': '@style/StarHelmWidgetPopupTheme',
        'android:excludeFromRecents': 'true',
        'android:taskAffinity': '',
      },
    });
    ensureActivity('.widget.StarHelmWidgetTaskDetailActivity', {
      $: {
        'android:name': '.widget.StarHelmWidgetTaskDetailActivity',
        'android:exported': 'false',
        'android:theme': '@style/StarHelmWidgetPopupTheme',
        'android:excludeFromRecents': 'true',
        'android:taskAffinity': '',
      },
    });
    ensureActivity('.widget.StarHelmWidgetImageViewerActivity', {
      $: {
        'android:name': '.widget.StarHelmWidgetImageViewerActivity',
        'android:exported': 'false',
        'android:theme': '@android:style/Theme.Translucent.NoTitleBar',
        'android:excludeFromRecents': 'true',
        'android:taskAffinity': '',
      },
    });
    ensureActivity('.widget.StarHelmWidgetViewPickerActivity', {
      $: {
        'android:name': '.widget.StarHelmWidgetViewPickerActivity',
        'android:exported': 'false',
        'android:theme': '@style/StarHelmWidgetPopupTheme',
        'android:excludeFromRecents': 'true',
        'android:taskAffinity': '',
      },
    });
    ensureActivity('.widget.StarHelmWidgetSearchActivity', {
      $: {
        'android:name': '.widget.StarHelmWidgetSearchActivity',
        'android:exported': 'false',
        'android:theme': '@style/StarHelmWidgetPopupTheme',
        'android:excludeFromRecents': 'true',
        'android:taskAffinity': '',
        'android:windowSoftInputMode': 'adjustResize|stateVisible',
      },
    });
    ensureActivity('.widget.StarHelmWidgetCelebrateActivity', {
      $: {
        'android:name': '.widget.StarHelmWidgetCelebrateActivity',
        'android:exported': 'false',
        'android:theme': '@android:style/Theme.Translucent.NoTitleBar',
        'android:excludeFromRecents': 'true',
        'android:noHistory': 'true',
        'android:launchMode': 'singleTop',
        'android:taskAffinity': '',
      },
    });

    // 3. RemoteViewsServices for API < 31 scrollable ListView fallback
    ensureWidgetService(app, '.widget.StarHelmWidgetService');
    ensureWidgetService(app, '.widget.StarHelmCalendarWidgetService');

    return cfg;
  });

  if (withMainApplication) {
    config = withMainApplication(config, cfg => {
      if (cfg.modResults?.contents) {
        cfg.modResults.contents = patchMainApplicationSource(cfg.modResults.contents);
      }
      return cfg;
    });
  }

  return config;
}

withStarHelmWidget.writeAndroidWidgetFiles = writeAndroidWidgetFiles;
withStarHelmWidget.patchMainApplicationSource = patchMainApplicationSource;
module.exports = withStarHelmWidget;
