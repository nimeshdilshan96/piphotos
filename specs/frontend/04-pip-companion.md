# Pip companion

Pip is the blue vector character beside search. Its face glances in different directions while idle and blinks periodically. There is no sleep state or sleep text.

Non-touch pointer movement within 220 CSS pixels starts eye tracking. Tracking continues out to 240 pixels to prevent flickering at the boundary. Leaving the area releases the gaze and resumes automatic glances. Search focus, typing, empty results, gallery interaction and clicking Pip trigger brief expressions.

When the controls dock or return, Pip animates between the old and new positions over 540 ms. Reduced motion disables that flight, cursor tracking, blinking and idle glances. Automatic glances pause in a hidden tab.

Check that Pip follows a nearby pointer, looks away again when it leaves, and stays beside search when scrolling rapidly in both directions. Check touch input separately so tapping search never requires a hover.
