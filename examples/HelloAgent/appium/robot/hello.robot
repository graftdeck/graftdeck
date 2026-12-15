*** Settings ***
Library          AppiumLibrary    timeout=15 seconds    run_on_failure=No Operation
Library          OperatingSystem
Library          gateway.py
Test Teardown    Close All Applications

*** Variables ***
${APP_ID}    dev.graftdeck.helloagent

*** Test Cases ***
iOS Counter And Unlock
    [Tags]    ios
    Open Graftdeck Application    ios
    ...    platformName=iOS    appium:automationName=XCUITest    appium:bundleId=${APP_ID}
    ...    appium:newCommandTimeout=${300}
    Check Counter    accessibility_id=tap    accessibility_id=status
    Execute Script    mobile: enrollBiometric    isEnabled=${True}
    Wait Until Element Is Visible    accessibility_id=unlock
    Click Element    accessibility_id=unlock
    Sleep    2 seconds
    Wait Until Keyword Succeeds    6x    0 seconds
    ...    Match And Check Unlock    accessibility_id\=lock    mobile: sendBiometricMatch
    ...    type=%{GRAFTDECK_IOS_BIOMETRIC=faceId}    match=${True}
    Save Artifacts    ios
    Log To Console    PASS (ios): Tapped 3 times and Unlocked. Saved source.xml and screenshot.png.

Android Counter And Unlock
    [Tags]    android
    Open Graftdeck Application    android
    ...    platformName=Android    appium:automationName=UiAutomator2    appium:appPackage=${APP_ID}
    ...    appium:appActivity=.MainActivity    appium:newCommandTimeout=${300}
    Check Counter    id=${APP_ID}:id/tap    id=${APP_ID}:id/status
    ${skip_biometrics}=    Get Environment Variable    GRAFTDECK_SKIP_BIOMETRICS    0
    IF    $skip_biometrics == '1'
        Log To Console    SKIP (android): fingerprint simulation disabled for this engine.
    ELSE
        Execute Script    mobile: enrollBiometric    isEnabled=${True}
        Wait Until Element Is Visible    id=${APP_ID}:id/unlock
        Click Element    id=${APP_ID}:id/unlock
        Sleep    2 seconds
        Wait Until Keyword Succeeds    6x    0 seconds
        ...    Match And Check Unlock    id\=${APP_ID}:id/lock    mobile: fingerprint    fingerprintId=${1}
        Log To Console    Unlocked
    END
    Save Artifacts    android
    Log To Console    PASS (android): Tapped 3 times. Saved source.xml and screenshot.png.

*** Keywords ***
Check Counter
    [Arguments]    ${tap}    ${status}
    ${session_url}=    Get Capability    graftdeck:sessionUrl
    Log To Console    Watch live: ${session_url}
    Wait Until Element Is Visible    ${tap}
    FOR    ${index}    IN RANGE    3
        Click Element    ${tap}
    END
    Wait Until Keyword Succeeds    15 seconds    500 milliseconds
    ...    Element Text Should Be    ${status}    Tapped 3 times

Match And Check Unlock
    # The locator's "=" is escaped where this is called: with &{parameters}, Robot reads name=value as a named argument.
    [Arguments]    ${lock}    ${script}    &{parameters}
    Execute Script    ${script}    &{parameters}
    Wait Until Keyword Succeeds    5 seconds    500 milliseconds
    ...    Element Text Should Be    ${lock}    Unlocked

Save Artifacts
    [Arguments]    ${platform}
    ${directory}=    Join Path    ${OUTPUT DIR}    ${platform}
    Create Directory    ${directory}
    ${source}=    Get Source
    Should Not Be Empty    ${source}
    Create File    ${directory}${/}source.xml    ${source}
    Capture Page Screenshot    ${directory}${/}screenshot.png
    File Should Not Be Empty    ${directory}${/}screenshot.png
