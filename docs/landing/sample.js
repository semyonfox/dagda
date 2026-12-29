// synthetic daily --group-by agent,model --json, retaining only the fields shown
const sampleReport = {
  "command": "daily",
  "group_by": ["agent", "model"],
  "rows": [
    {"key": "2026-12-07", "usage": {"input": 358000, "output": 94000, "cache_read": 1105000, "cache_write": 35000, "reasoning": 12000}, "cost": 1.3595500000000007, "turns": 27, "breakdown": [
      {"key": "claude", "usage": {"input": 70000, "output": 14000, "cache_read": 301000, "cache_write": 35000}, "cost": 0.64155, "turns": 7, "breakdown": [
        {"key": "claude-sonnet-4-6", "usage": {"input": 70000, "output": 14000, "cache_read": 301000, "cache_write": 35000}, "cost": 0.64155, "turns": 7}
      ]},
      {"key": "codex", "usage": {"input": 48000, "output": 20000, "cache_read": 744000, "cache_write": 0, "reasoning": 12000}, "cost": 0.4942000000000001, "turns": 8, "breakdown": [
        {"key": "gpt-5.3-codex", "usage": {"input": 48000, "output": 20000, "cache_read": 744000, "cache_write": 0, "reasoning": 12000}, "cost": 0.4942000000000001, "turns": 8}
      ]},
      {"key": "gemini", "usage": {"input": 240000, "output": 60000, "cache_read": 60000, "cache_write": 0}, "cost": 0.22380000000000003, "turns": 12, "breakdown": [
        {"key": "gemini-2.5-flash", "usage": {"input": 240000, "output": 60000, "cache_read": 60000, "cache_write": 0}, "cost": 0.22380000000000003, "turns": 12}
      ]}
    ]},
    {"key": "2026-12-08", "usage": {"input": 424000, "output": 117000, "cache_read": 2125000, "cache_write": 102000, "reasoning": 18000}, "cost": 3.43375, "turns": 42, "breakdown": [
      {"key": "claude", "usage": {"input": 240000, "output": 54000, "cache_read": 924000, "cache_write": 102000}, "cost": 2.5496999999999996, "turns": 21, "breakdown": [
        {"key": "claude-sonnet-4-6", "usage": {"input": 180000, "output": 36000, "cache_read": 774000, "cache_write": 90000}, "cost": 1.6497, "turns": 18},
        {"key": "claude-opus-4-6", "usage": {"input": 60000, "output": 18000, "cache_read": 150000, "cache_write": 12000}, "cost": 0.9000000000000001, "turns": 3}
      ]},
      {"key": "codex", "usage": {"input": 84000, "output": 38000, "cache_read": 1176000, "cache_write": 0, "reasoning": 18000}, "cost": 0.7908000000000003, "turns": 16, "breakdown": [
        {"key": "gpt-5.3-codex", "usage": {"input": 72000, "output": 30000, "cache_read": 1116000, "cache_write": 0, "reasoning": 18000}, "cost": 0.7413000000000002, "turns": 12},
        {"key": "gpt-5.4-mini", "usage": {"input": 12000, "output": 8000, "cache_read": 60000, "cache_write": 0}, "cost": 0.0495, "turns": 4}
      ]},
      {"key": "gemini", "usage": {"input": 100000, "output": 25000, "cache_read": 25000, "cache_write": 0}, "cost": 0.09325000000000001, "turns": 5, "breakdown": [
        {"key": "gemini-2.5-flash", "usage": {"input": 100000, "output": 25000, "cache_read": 25000, "cache_write": 0}, "cost": 0.09325000000000001, "turns": 5}
      ]}
    ]},
    {"key": "2026-12-09", "usage": {"input": 584000, "output": 162000, "cache_read": 1682000, "cache_write": 118000, "reasoning": 6000}, "cost": 6.375499999999998, "turns": 37, "breakdown": [
      {"key": "claude", "usage": {"input": 440000, "output": 122000, "cache_read": 1280000, "cache_write": 118000}, "cost": 6.016499999999998, "turns": 27, "breakdown": [
        {"key": "claude-opus-4-6", "usage": {"input": 340000, "output": 102000, "cache_read": 850000, "cache_write": 68000}, "cost": 5.099999999999999, "turns": 17},
        {"key": "claude-sonnet-4-6", "usage": {"input": 100000, "output": 20000, "cache_read": 430000, "cache_write": 50000}, "cost": 0.9165, "turns": 10}
      ]},
      {"key": "codex", "usage": {"input": 24000, "output": 10000, "cache_read": 372000, "cache_write": 0, "reasoning": 6000}, "cost": 0.24710000000000001, "turns": 4, "breakdown": [
        {"key": "gpt-5.3-codex", "usage": {"input": 24000, "output": 10000, "cache_read": 372000, "cache_write": 0, "reasoning": 6000}, "cost": 0.24710000000000001, "turns": 4}
      ]},
      {"key": "gemini", "usage": {"input": 120000, "output": 30000, "cache_read": 30000, "cache_write": 0}, "cost": 0.11190000000000001, "turns": 6, "breakdown": [
        {"key": "gemini-2.5-flash", "usage": {"input": 120000, "output": 30000, "cache_read": 30000, "cache_write": 0}, "cost": 0.11190000000000001, "turns": 6}
      ]}
    ]},
    {"key": "2026-12-10", "usage": {"input": 650000, "output": 190000, "cache_read": 3170000, "cache_write": 120000, "reasoning": 30000}, "cost": 4.87875, "turns": 65, "breakdown": [
      {"key": "claude", "usage": {"input": 300000, "output": 70000, "cache_read": 1110000, "cache_write": 120000}, "cost": 3.3329999999999993, "turns": 25, "breakdown": [
        {"key": "claude-sonnet-4-6", "usage": {"input": 200000, "output": 40000, "cache_read": 860000, "cache_write": 100000}, "cost": 1.833, "turns": 20},
        {"key": "claude-opus-4-6", "usage": {"input": 100000, "output": 30000, "cache_read": 250000, "cache_write": 20000}, "cost": 1.5000000000000002, "turns": 5}
      ]},
      {"key": "codex", "usage": {"input": 150000, "output": 70000, "cache_read": 2010000, "cache_write": 0, "reasoning": 30000}, "cost": 1.3592500000000003, "turns": 30, "breakdown": [
        {"key": "gpt-5.3-codex", "usage": {"input": 120000, "output": 50000, "cache_read": 1860000, "cache_write": 0, "reasoning": 30000}, "cost": 1.2355, "turns": 20},
        {"key": "gpt-5.4-mini", "usage": {"input": 30000, "output": 20000, "cache_read": 150000, "cache_write": 0}, "cost": 0.12374999999999999, "turns": 10}
      ]},
      {"key": "gemini", "usage": {"input": 200000, "output": 50000, "cache_read": 50000, "cache_write": 0}, "cost": 0.18650000000000003, "turns": 10, "breakdown": [
        {"key": "gemini-2.5-flash", "usage": {"input": 200000, "output": 50000, "cache_read": 50000, "cache_write": 0}, "cost": 0.18650000000000003, "turns": 10}
      ]}
    ]},
    {"key": "2026-12-11", "usage": {"input": 554000, "output": 145500, "cache_read": 1619000, "cache_write": 92000, "reasoning": 10500, "unclassified": 40000}, "cost": 3.1094250000000008, "turns": 46, "unpriced": 2, "breakdown": [
      {"key": "claude", "usage": {"input": 220000, "output": 50000, "cache_read": 838000, "cache_write": 92000}, "cost": 2.3663999999999996, "turns": 19, "breakdown": [
        {"key": "claude-sonnet-4-6", "usage": {"input": 160000, "output": 32000, "cache_read": 688000, "cache_write": 80000}, "cost": 1.4664, "turns": 16},
        {"key": "claude-opus-4-6", "usage": {"input": 60000, "output": 18000, "cache_read": 150000, "cache_write": 12000}, "cost": 0.9000000000000001, "turns": 3}
      ]},
      {"key": "codex", "usage": {"input": 54000, "output": 25500, "cache_read": 711000, "cache_write": 0, "reasoning": 10500}, "cost": 0.48192500000000016, "turns": 11, "breakdown": [
        {"key": "gpt-5.3-codex", "usage": {"input": 42000, "output": 17500, "cache_read": 651000, "cache_write": 0, "reasoning": 10500}, "cost": 0.43242500000000006, "turns": 7},
        {"key": "gpt-5.4-mini", "usage": {"input": 12000, "output": 8000, "cache_read": 60000, "cache_write": 0}, "cost": 0.0495, "turns": 4}
      ]},
      {"key": "gemini", "usage": {"input": 280000, "output": 70000, "cache_read": 70000, "cache_write": 0, "unclassified": 40000}, "cost": 0.26110000000000005, "turns": 16, "unpriced": 2, "breakdown": [
        {"key": "gemini-2.5-flash", "usage": {"input": 280000, "output": 70000, "cache_read": 70000, "cache_write": 0}, "cost": 0.26110000000000005, "turns": 14},
        {"key": "(unknown)", "usage": {"input": 0, "output": 0, "cache_read": 0, "cache_write": 0, "unclassified": 40000}, "cost": 0, "turns": 2, "unpriced": 2}
      ]}
    ]},
    {"key": "2026-12-13", "usage": {"input": 280000, "output": 78000, "cache_read": 577000, "cache_write": 45000}, "cost": 1.0978000000000003, "turns": 27, "breakdown": [
      {"key": "claude", "usage": {"input": 90000, "output": 18000, "cache_read": 387000, "cache_write": 45000}, "cost": 0.82485, "turns": 9, "breakdown": [
        {"key": "claude-sonnet-4-6", "usage": {"input": 90000, "output": 18000, "cache_read": 387000, "cache_write": 45000}, "cost": 0.82485, "turns": 9}
      ]},
      {"key": "gemini", "usage": {"input": 160000, "output": 40000, "cache_read": 40000, "cache_write": 0}, "cost": 0.14920000000000003, "turns": 8, "breakdown": [
        {"key": "gemini-2.5-flash", "usage": {"input": 160000, "output": 40000, "cache_read": 40000, "cache_write": 0}, "cost": 0.14920000000000003, "turns": 8}
      ]},
      {"key": "codex", "usage": {"input": 30000, "output": 20000, "cache_read": 150000, "cache_write": 0}, "cost": 0.12374999999999999, "turns": 10, "breakdown": [
        {"key": "gpt-5.4-mini", "usage": {"input": 30000, "output": 20000, "cache_read": 150000, "cache_write": 0}, "cost": 0.12374999999999999, "turns": 10}
      ]}
    ]}
  ]
}
